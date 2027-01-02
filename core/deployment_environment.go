package gateway

import (
	"bytes"
	"encoding/base64"
	"errors"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/api-go/cast"
	"github.com/api-go/config"
	"github.com/api-go/file"
	"github.com/api-go/redis"
	"github.com/api-go/safe"
)

func (m *Manager) deploymentRegistryURL(app deploymentApp) (string, error) {
	if m.config.DeploymentRegistry != "" {
		if address := deploymentRegistryURL(m.config.DeploymentRegistry); address != "" {
			return address, nil
		}
		return "", errors.New("invalid Gateway deployment registry URL")
	}
	m.mu.Lock()
	registry := m.registryName
	m.mu.Unlock()
	if address := deploymentRegistryURL(registry); address != "" {
		return address, nil
	}
	if registry == "" {
		return deploymentRegistryURL(app.Files["registry"]), nil
	}
	settings := map[string]redis.Config{}
	if err := config.Load(&settings, "redis"); err != nil {
		return "", errors.New("could not read Discover Redis configuration")
	}
	entry, exists := settings[registry]
	if !exists || entry.Host == "" {
		return deploymentRegistryURL(app.Files["registry"]), nil
	}
	password := entry.Password
	if aes := deploymentConfigAES.Load(); aes != nil && password != "" {
		if ciphertext, err := base64.URLEncoding.DecodeString(password); err == nil {
			if decrypted, err := aes.Decrypt(ciphertext); err == nil {
				defer decrypted.Close()
				plain := decrypted.Open()
				defer plain.Close()
				password = plain.String()
			}
		}
	}
	address := url.URL{Scheme: "redis", Host: entry.Host, Path: "/" + cast.String(entry.DB)}
	if password != "" || entry.Username != "" {
		address.User = url.UserPassword(entry.Username, password)
	}
	return address.String(), nil
}

func (m *Manager) deploymentEnvironment(app deploymentApp, sealed []byte) (*safe.SafeBuf, error) {
	env := map[string]string{}
	if active := m.active.Load(); active != nil && active.dns != nil && active.dns.settings.Resolver != "" && app.Image == "process" {
		env["SERVICE_DNS"] = active.dns.settings.Resolver
	}
	if app.Service != "" {
		env["DISCOVER_APP"] = app.Service
		env["APP"] = app.Service // service.Config.App in the supported config version.
		registry, err := m.deploymentRegistryURL(app)
		if err != nil {
			return nil, err
		}
		if registry != "" {
			env["DISCOVER_REGISTRY"] = registry
			env["REGISTER"] = registry // service.Config.Register in the supported version.
			env["REGISTRY"] = registry // discover.Init loads a flat Config structure.
		}
	}
	env["LOG_FILE"] = "/logs/service.log"
	env["LOG_SPLITTAG"] = "20060102"
	env["FILE"] = env["LOG_FILE"] // log.Config is loaded into a flat struct.
	env["SPLITTAG"] = env["LOG_SPLITTAG"]
	env["NOCOMPRESS"] = "false"
	if err := m.setDeploymentLogEnvironment(env, app); err != nil {
		return nil, err
	}
	if len(sealed) > 0 {
		doc, err := readDeploymentYAML(string(sealed))
		if err != nil {
			return nil, err
		}
		service, err := deploymentYAMLMap(doc, "service")
		if err != nil {
			return nil, err
		}
		if name, ok := deploymentYAMLValue(service, "App").(string); ok && name != "" {
			env["APP"], env["DISCOVER_APP"] = name, name
		}
		if root, ok := deploymentYAMLValue(service, "AccessTokenRoot").(string); ok && root != "" {
			env["ACCESSTOKENROOT"] = root
		}
		if callers, ok := deploymentYAMLValue(service, "AccessTokenCallers").(map[string]any); ok {
			raw, err := cast.ToJSONBytes(callers)
			if err != nil {
				return nil, err
			}
			env["ACCESSTOKENCALLERS"] = string(raw)
			safe.ZeroMemory(raw)
		}
		if calls, ok := deploymentYAMLValue(service, "Calls").(map[string]any); ok && len(calls) > 0 {
			// config merges the map but replaces each supplied target configuration.
			// Keep bundled timeout and protocol settings when injecting its token.
			if app.Tag != "" && (app.EnvTemplate || app.Files["env.yaml"] == "") {
				raw, err := file.Read(filepath.Join(m.deploymentVersionDir(app.ID, app.Tag), "env.yaml"))
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					return nil, err
				}
				base, err := readDeploymentYAML(raw)
				if err != nil {
					return nil, err
				}
				if svc, ok := deploymentYAMLValue(base, "service").(map[string]any); ok {
					if bundled, ok := deploymentYAMLValue(svc, "Calls").(map[string]any); ok {
						for target, fields := range calls {
							original, ok := bundled[target].(map[string]any)
							if !ok {
								continue
							}
							overrides, ok := fields.(map[string]any)
							if !ok {
								continue
							}
							for name, value := range overrides {
								deploymentYAMLValue(original, name)
								original[name] = value
							}
							calls[target] = original
						}
					}
				}
			}
			raw, err := cast.ToJSONBytes(calls)
			if err != nil {
				return nil, err
			}
			env["CALLS"] = string(raw)
			safe.ZeroMemory(raw)
		}
	}
	if len(env) == 0 {
		return nil, nil
	}
	var output bytes.Buffer
	defer func() { safe.ZeroMemory(output.Bytes()) }()
	for _, key := range slices.Sorted(maps.Keys(env)) {
		value := env[key]
		if strings.ContainsAny(key, "\x00\r\n=") || strings.ContainsAny(value, "\x00\r\n") {
			return nil, errors.New("deployment environment contains an unsupported control character")
		}
		output.WriteString(key + "=" + value + "\n")
	}
	return safe.NewSafeBuf(output.Bytes()), nil
}
