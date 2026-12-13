package gateway

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/api-go/crypto"
	"github.com/api-go/safe"
	"github.com/api-go/service/credential"
	"gopkg.in/yaml.v3"
)

var deploymentConfigAES atomic.Pointer[crypto.Symmetric]

func init() {
	crypto.OnSetDefaultAES(func(active *crypto.Symmetric) { deploymentConfigAES.Store(active) })
}

func deploymentServiceName(app deploymentApp) string {
	if app.Service != "" {
		return app.Service
	}
	return app.ID
}

func readDeploymentYAML(raw string) (map[string]any, error) {
	doc := map[string]any{}
	if raw != "" {
		if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
			return nil, errors.New("invalid service env.yaml")
		}
	}
	if doc == nil {
		doc = map[string]any{}
	}
	return doc, nil
}

func writeDeploymentYAML(doc map[string]any) ([]byte, error) {
	var output bytes.Buffer
	encoder := yaml.NewEncoder(&output)
	encoder.SetIndent(2)
	if err := encoder.Encode(doc); err != nil {
		return nil, err
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
}

func deploymentYAMLValue(parent map[string]any, name string) any {
	if value, ok := parent[name]; ok {
		return value
	}
	for key, value := range parent {
		if strings.EqualFold(key, name) {
			delete(parent, key)
			parent[name] = value
			return value
		}
	}
	return nil
}

func deploymentYAMLMap(parent map[string]any, name string) (map[string]any, error) {
	if value := deploymentYAMLValue(parent, name); value != nil {
		child, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("env.yaml %s must be a mapping", name)
		}
		return child, nil
	}
	child := map[string]any{}
	parent[name] = child
	return child, nil
}

func deploymentRootFor(state *deploymentState, target deploymentApp, aes *crypto.Symmetric) (string, error) {
	if existing := state.ServiceRoots[target.ID]; existing != "" {
		return existing, nil
	}
	doc, err := readDeploymentYAML(target.Files["env.yaml"])
	if err != nil {
		return "", err
	}
	svc, err := deploymentYAMLMap(doc, "service")
	if err != nil {
		return "", err
	}
	root, _ := deploymentYAMLValue(svc, "AccessTokenRoot").(string)
	if root == "" {
		root, err = credential.NewRoot(aes)
		if err != nil {
			return "", err
		}
	}
	state.ServiceRoots[target.ID] = root
	return root, nil
}

// Import validates an existing service root without replacing an established root.
func importDeploymentServiceRoot(state *deploymentState, app deploymentApp, root string) error {
	if current := state.ServiceRoots[app.ID]; current != "" && current != root {
		return errors.New("application already has a different service root")
	}
	aes := deploymentConfigAES.Load()
	name := deploymentServiceName(app)
	wire, err := credential.Derive(aes, root, name, name)
	if err != nil && strings.HasPrefix(root, "service-root-v1.") {
		wire, err = credential.Derive(aes, strings.TrimPrefix(root, "service-root-v1."), name, name)
	}
	defer safe.ZeroMemory(wire)
	if err != nil {
		return errors.New("existing service root cannot be opened with Gateway confAES")
	}
	state.ServiceRoots[app.ID] = root
	return nil
}

// A published grant uses the same encrypted caller envelope until its
// root or service identity changes. Legacy roots retain their on-node format.
func deploymentCallerToken(state *deploymentState, aes *crypto.Symmetric, root, caller, target string) (string, error) {
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(root+"\x00"+caller+"\x00"+target)))
	if stored := state.ServiceTokens[key]; stored != "" {
		return stored, nil
	}
	token, err := credential.Issue(aes, aes, root, caller, target)
	if err != nil && strings.HasPrefix(root, "service-root-v1.") {
		token, err = credential.Issue(aes, aes, strings.TrimPrefix(root, "service-root-v1."), caller, target)
	}
	if err != nil {
		return "", err
	}
	if state.ServiceTokens == nil {
		state.ServiceTokens = make(map[string]string)
	}
	state.ServiceTokens[key] = token
	return token, nil
}

// Resolve managed grants into a sealed, release-specific env.yaml. The stored
// app draft and its management response never contain generated credentials.
func (m *Manager) deploymentCredentialConfig(state *deploymentState, app deploymentApp) (string, error) {
	inbound := map[string]int{}
	for id, level := range app.Callers {
		if state.Apps[id].ID == "" {
			inbound[id] = level
		}
	}
	outbound := map[string]deploymentApp{}
	name := deploymentServiceName(app)
	for _, caller := range state.Apps {
		if caller.ID == app.ID {
			continue
		}
		level := app.Callers[caller.ID]
		if level == 0 {
			level = app.Callers[deploymentServiceName(caller)]
		}
		if level > 0 {
			inbound[deploymentServiceName(caller)] = level
		}
		if caller.Callers[app.ID] > 0 || caller.Callers[name] > 0 {
			destination := deploymentServiceName(caller)
			if _, duplicate := outbound[destination]; duplicate {
				return "", errors.New("multiple deployment apps have the same service identity")
			}
			outbound[destination] = caller
		}
	}
	if len(inbound) == 0 && len(outbound) == 0 && state.ServiceRoots[app.ID] == "" {
		return "", nil
	}
	aes := deploymentConfigAES.Load()
	if aes == nil {
		return "", errors.New("Gateway confAES is unavailable")
	}
	doc, err := readDeploymentYAML(app.Files["env.yaml"])
	if err != nil {
		return "", err
	}
	svc, err := deploymentYAMLMap(doc, "service")
	if err != nil {
		return "", err
	}
	deploymentYAMLValue(svc, "App")
	svc["App"] = name
	if len(inbound) > 0 || state.ServiceRoots[app.ID] != "" {
		root, err := deploymentRootFor(state, app, aes)
		if err != nil {
			return "", err
		}
		deploymentYAMLValue(svc, "AccessTokenRoot")
		svc["AccessTokenRoot"] = root
		deploymentYAMLValue(svc, "AccessTokenCallers")
		svc["AccessTokenCallers"] = inbound
	}
	calls, err := deploymentYAMLMap(svc, "Calls")
	if err != nil {
		return "", err
	}
	for target, targetApp := range outbound {
		root, err := deploymentRootFor(state, targetApp, aes)
		if err != nil {
			return "", err
		}
		token, err := deploymentCallerToken(state, aes, root, name, target)
		if err != nil {
			return "", err
		}
		call, err := deploymentYAMLMap(calls, target)
		if err != nil {
			return "", err
		}
		deploymentYAMLValue(call, "Token")
		call["Token"] = token
	}
	raw, err := writeDeploymentYAML(doc)
	if err != nil {
		return "", err
	}
	defer safe.ZeroMemory(raw)
	return m.seal(raw)
}

func (m *Manager) deploymentRuntimeApp(release deploymentRelease) (deploymentApp, error) {
	app := release.App
	var sealed []byte
	if release.ServiceConfig != "" {
		var err error
		sealed, err = m.open(release.ServiceConfig)
		if err != nil {
			return app, err
		}
		defer safe.ZeroMemory(sealed)
	}
	env, err := m.deploymentEnvironment(app, sealed)
	if err != nil {
		return app, err
	}
	app.runtimeEnv = env
	return app, nil
}
