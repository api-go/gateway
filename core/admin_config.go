package gateway

import (
	"fmt"
	"github.com/api-go/encoding"
	"github.com/api-go/file"
	"github.com/api-go/safe"
	"net"
	"os"
	"path/filepath"
)

// DefaultAdminListen returns the IPv4 wildcard management listener.
func DefaultAdminListen() (string, error) {
	return "0.0.0.0:81", nil
}

func resolveAdminConfig(config *Config) error {
	if config.AdminDisabled {
		return nil
	}
	if config.AdminListen == "" {
		listen, err := DefaultAdminListen()
		if err != nil {
			return err
		}
		config.AdminListen = listen
	}
	_, port, err := net.SplitHostPort(config.AdminListen)
	if err != nil || port == "" {
		return fmt.Errorf("invalid AdminListen %q; expected IP:port", config.AdminListen)
	}
	return nil
}

// WriteDefaultAdminConfig creates a small first-start template without replacing existing files.
func WriteDefaultAdminConfig(name string, config Config) error {
	if file.Exists(name) {
		return nil
	}
	if err := resolveAdminConfig(&config); err != nil {
		return err
	}
	value := fmt.Sprintf("# Gateway management; set AdminListen to override the default IPv4 wildcard.\nAdminDisabled: %t\nAdminListen: %q\n", config.AdminDisabled, config.AdminListen)
	temporary := filepath.Join(filepath.Dir(name), ".go-gateway-config-"+encoding.Hex(safe.MakeSafeToken(6)))
	if err := privateWrite(temporary, []byte(value)); err != nil {
		return err
	}
	defer file.Remove(temporary)
	if err := os.Link(temporary, name); err != nil && !os.IsExist(err) {
		return err
	}
	return nil
}

// Match config.Load's search locations so first-start generation cannot shadow
// an existing executable-directory or home-directory Gateway configuration.
func hasGatewayConfig() bool {
	directories := []string{"."}
	if executable, err := os.Executable(); err == nil {
		directories = append(directories, filepath.Dir(executable))
	}
	if home, err := os.UserHomeDir(); err == nil {
		directories = append(directories, home)
	}
	for _, directory := range directories {
		for _, extension := range []string{"yaml", "yml", "json"} {
			if file.Exists(filepath.Join(directory, "gateway."+extension)) {
				return true
			}
		}
	}
	return false
}
