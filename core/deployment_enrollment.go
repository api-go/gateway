package gateway

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/api-go/cast"
	"github.com/api-go/safe"
	"github.com/api-go/service"
	"golang.org/x/crypto/ssh"
)

const deploymentEnrollmentRoute = "/api/deployment/enroll/"

type deploymentEnrollment struct {
	URL     string
	Expires time.Time
}

func (m *Manager) newDeploymentEnrollment(origin string) (string, error) {
	if m.config.DeploymentInstallURL != "" {
		origin = m.config.DeploymentInstallURL
	}
	address, err := url.Parse(origin)
	if err != nil || address.Host == "" || address.User != nil || (address.Scheme != "https" && address.Scheme != "http") {
		return "", errors.New("a reachable management origin is required")
	}
	if err = m.deploymentSyncKey(); err != nil {
		return "", err
	}
	token := fmt.Sprintf("%x", safe.MakeSafeToken(32))
	address.Path = deploymentEnrollmentRoute + token
	address.RawPath = ""
	address.RawQuery = ""
	address.Fragment = ""
	value := address.String()
	key := m.deploymentRedisKey(fmt.Sprintf("enroll:%x", sha256.Sum256([]byte(token))))
	if m.rd != nil {
		if err = m.rd.Do("SET", key, value, "EX", 900).Error; err != nil {
			return "", err
		}
	} else {
		m.deploymentTokens.Store(key, deploymentEnrollment{URL: value, Expires: time.Now().Add(15 * time.Minute)})
	}
	return "curl -fsSL " + deploymentQuote(value) + " | sudo sh", nil
}

func (m *Manager) handleDeploymentEnrollment(w http.ResponseWriter, r *http.Request, token string) {
	key := m.deploymentRedisKey(fmt.Sprintf("enroll:%x", sha256.Sum256([]byte(token))))
	var endpoint string
	if m.rd != nil {
		endpoint = m.rd.Do("GET", key).String()
	} else if item, ok := m.deploymentTokens.Load(key); ok {
		enrollment := item.(deploymentEnrollment)
		if time.Now().Before(enrollment.Expires) {
			endpoint = enrollment.URL
		}
	}
	if endpoint == "" {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodGet {
		state, _, err := m.loadDeployments()
		if err != nil {
			http.Error(w, "deployment key unavailable", 503)
			return
		}
		signer, err := m.deploymentSigner(state)
		if err != nil {
			http.Error(w, "deployment key unavailable", 503)
			return
		}
		pubKey := string(bytes.TrimSpace(ssh.MarshalAuthorizedKey(signer.PublicKey())))
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		writeDeploymentInstaller(w, pubKey)
		_, _ = fmt.Fprintf(w, deploymentEnrollScript, deploymentQuote(service.GetServerIp()), deploymentQuote(endpoint))
		return
	}
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
	if err != nil {
		http.Error(w, "invalid node registration", 400)
		return
	}
	values := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(values) != 5 {
		http.Error(w, "invalid node registration", 400)
		return
	}
	address := net.ParseIP(values[1])
	if address == nil {
		http.Error(w, "invalid node address", 400)
		return
	}
	node := deploymentNode{ID: values[0], Name: values[0], Address: net.JoinHostPort(address.String(), "22"), Fingerprint: values[2],
		CPU: cast.Int(values[3]), MemoryKiB: cast.Int64(values[4])}
	if !deploymentNodeValid(node) || node.Fingerprint == "" || node.CPU < 1 || node.MemoryKiB < 1 {
		http.Error(w, "invalid node name, LAN address, fingerprint or hardware", 400)
		return
	}
	if m.rd != nil {
		if !m.rd.Do("DEL", key).Bool() {
			http.NotFound(w, r)
			return
		}
	} else if _, ok := m.deploymentTokens.LoadAndDelete(key); !ok {
		http.NotFound(w, r)
		return
	}
	if err := m.changeDeployments(func(state *deploymentState) error {
		for id, existing := range state.Nodes {
			if existing.Address == node.Address && existing.Fingerprint == node.Fingerprint {
				node.ID = id
				if existing.Name != "" {
					node.Name = existing.Name
				}
			} else if id == node.ID || existing.Address == node.Address {
				return errors.New("node hostname or address already belongs to another enrollment")
			}
		}
		state.Nodes[node.ID] = node
		return nil
	}); err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"id": node.ID})
}

const deploymentEnrollScript = `
gateway_lan=%s
join_url=%s
node_ip="$(ip -4 route get "$gateway_lan" | awk '{for (i=1;i<NF;i++) if ($i=="src") {print $(i+1); exit}}')"
node_name="$(hostname -s)"
node_key="$(ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub | awk '{print $2}')"
memory="$(awk '/^MemTotal:/ {print $2}' /proc/meminfo)"
printf '%%s\n' "$node_name" "$node_ip" "$node_key" "$(nproc)" "$memory" |
 curl -fsS -X POST --data-binary @- "$join_url"
echo
`
