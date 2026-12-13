package gateway

import (
	"errors"
	"maps"
	"net/url"
	"strings"
)

func deploymentRegistryURL(raw string) string {
	value := strings.TrimSpace(raw)
	address, err := url.Parse(value)
	if err != nil || address.Hostname() == "" || (address.Scheme != "redis" && address.Scheme != "rediss") {
		return ""
	}
	return value
}

// Normalize the editor representation only. The original file remains in stored
// releases for previously built binaries and older Gateway rollout workers.
func deploymentEditorConfig(app deploymentApp) deploymentApp {
	registry := deploymentRegistryURL(app.Files["registry"])
	if registry == "" {
		return app
	}
	doc, err := readDeploymentYAML(app.Files["env.yaml"])
	if err != nil {
		return app
	}
	service, err := deploymentYAMLMap(doc, "service")
	if err != nil {
		return app
	}
	current := deploymentYAMLValue(service, "Register")
	if current != nil && current != registry {
		return app
	}
	files := maps.Clone(app.Files)
	if current == nil {
		service["Register"] = registry
		raw, err := writeDeploymentYAML(doc)
		if err != nil {
			return app
		}
		files["env.yaml"] = string(raw)
	}
	delete(files, "registry")
	app.Files = files
	return app
}

func deploymentPreserveRegistryFile(previous, app deploymentApp) (deploymentApp, error) {
	if deploymentRegistryURL(previous.Files["registry"]) == "" {
		return app, nil
	}
	if registry, explicit := app.Files["registry"]; explicit {
		// An explicit empty value retires the legacy file after migrating the executable.
		if registry == "" {
			app.Files = maps.Clone(app.Files)
			delete(app.Files, "registry")
		}
		return app, nil
	}
	doc, err := readDeploymentYAML(app.Files["env.yaml"])
	if err != nil {
		return app, err
	}
	service, err := deploymentYAMLMap(doc, "service")
	if err != nil {
		return app, err
	}
	value, _ := deploymentYAMLValue(service, "Register").(string)
	registry := deploymentRegistryURL(value)
	if registry == "" {
		return app, errors.New("this application requires a Redis URL in env.yaml service.Register while its legacy executable is in use")
	}
	app.Files = maps.Clone(app.Files)
	app.Files["registry"] = registry + "\n"
	return app, nil
}
