package gateway

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/api-go/cast"
	"github.com/api-go/file"
	"github.com/api-go/safe"
)

const deploymentChunkSize = 5 << 20
const deploymentChunkRoute = "/api/deployment/chunks/"

func deploymentReplicaCount(members int) int {
	return members/2 + 1
}

func deploymentDigestValid(digest string) bool {
	if len(digest) != sha256.Size*2 || strings.ToLower(digest) != digest {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil
}

func (m *Manager) deploymentChunkPath(digest string) string {
	return filepath.Join(m.config.DataDir, "deployment", "chunks", digest)
}

func (m *Manager) storeDeploymentChunk(expected string, body io.Reader) (string, error) {
	m.artifactMu.RLock()
	defer m.artifactMu.RUnlock()
	directory := m.deploymentChunkPath("")
	if err := file.Mkdir(directory); err != nil {
		return "", err
	}
	// A temporary file on the same filesystem keeps readers from seeing partial writes.
	tmp, err := os.CreateTemp(directory, ".gateway-chunk-*")
	if err != nil {
		return "", err
	}
	defer file.Remove(tmp.Name())
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(tmp, hash), io.LimitReader(body, deploymentChunkSize+1))
	digest := hex.EncodeToString(hash.Sum(nil))
	if err == nil && (size == 0 || size > deploymentChunkSize || (expected != "" && digest != expected)) {
		err = errDeploymentChunk
	}
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	if err := file.Move(tmp.Name(), m.deploymentChunkPath(digest)); err != nil {
		return "", err
	}
	if m.rd != nil {
		return digest, m.rd.Do("SADD", m.deploymentRedisKey("chunk:"+digest), m.config.NodeID).Error
	}
	return digest, nil
}

var errDeploymentChunk = errors.New("invalid deployment chunk size or digest")

func (m *Manager) handleDeploymentChunkUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		w.Header().Set("Allow", http.MethodPut)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	digest := strings.TrimPrefix(r.URL.Path, deploymentChunkRoute)
	if digest != "" && !deploymentDigestValid(digest) {
		http.Error(w, "invalid deployment chunk digest", http.StatusBadRequest)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, deploymentChunkSize+1)
	actual, err := m.storeDeploymentChunk(digest, r.Body)
	if err != nil {
		if errors.Is(err, errDeploymentChunk) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		http.Error(w, "deployment chunk unavailable", http.StatusServiceUnavailable)
		return
	}
	if digest == "" {
		writeJSON(w, http.StatusCreated, map[string]string{"digest": actual})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (m *Manager) deploymentPeerListener() (net.Listener, error) {
	address := m.config.DeploymentListen
	if address == "" {
		address = net.JoinHostPort(m.clusterSourceAddress(), "0")
	}
	host, _, err := net.SplitHostPort(address)
	ip := net.ParseIP(host)
	if err != nil || ip == nil || (!ip.IsLoopback() && !deploymentLANAddress(ip, ip)) {
		return nil, errors.New("deployment listener requires a local LAN or loopback IP address")
	}
	return net.Listen("tcp", address)
}

func (m *Manager) deploymentPeerHandler(w http.ResponseWriter, r *http.Request) {
	local, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	var localIP net.IP
	if local != nil {
		localHost, _, _ := net.SplitHostPort(local.String())
		localIP = net.ParseIP(localHost)
	}
	if r.ProtoMajor != 2 || r.TLS != nil || r.Method != http.MethodGet ||
		!deploymentLANAddress(net.ParseIP(host), localIP) {
		http.NotFound(w, r)
		return
	}
	if r.URL.Path == affinityPeerPath {
		m.handleAffinityPeer(w, r)
		return
	}
	if !strings.HasPrefix(r.URL.Path, deploymentChunkRoute) {
		http.NotFound(w, r)
		return
	}
	raw, err := m.open(r.Header.Get("X-Gateway-Peer"))
	if err != nil {
		http.Error(w, "peer authentication required", http.StatusUnauthorized)
		return
	}
	defer safe.ZeroMemory(raw)
	fields := strings.SplitN(string(raw), "\n", 4)
	if len(fields) != 4 {
		http.Error(w, "invalid peer authentication", http.StatusUnauthorized)
		return
	}
	at := cast.Int64(fields[2])
	now := time.Now().Unix()
	if at < now-30 || at > now+30 ||
		subtle.ConstantTimeCompare([]byte(fields[0]), []byte(m.config.Prefix)) != 1 ||
		fields[1] != m.config.NodeID || fields[3] != r.Method+" "+r.URL.RequestURI() {
		http.Error(w, "invalid peer authentication", http.StatusUnauthorized)
		return
	}
	digest := strings.TrimPrefix(r.URL.Path, deploymentChunkRoute)
	if !deploymentDigestValid(digest) {
		http.NotFound(w, r)
		return
	}
	f, err := file.Open(m.deploymentChunkPath(digest))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		http.Error(w, "deployment chunk unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, digest, info.ModTime(), f)
}

// Match directly attached LANs, including locally routed address blocks that are
// outside RFC 1918. A loopback listener can only serve loopback peers.
func deploymentLANAddress(peer, local net.IP) bool {
	if peer == nil || peer.IsUnspecified() || peer.IsMulticast() {
		return false
	}
	if peer.IsLoopback() {
		return local == nil || local.IsLoopback()
	}
	if local != nil && local.IsLoopback() {
		return false
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return false
	}
	for _, iface := range interfaces {
		name := strings.ToLower(iface.Name)
		if iface.Flags&net.FlagUp == 0 || iface.Flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 ||
			strings.HasPrefix(name, "zt") || strings.HasPrefix(name, "docker") ||
			strings.HasPrefix(name, "veth") || strings.HasPrefix(name, "br-") {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, addr := range addrs {
			ip, subnet, err := net.ParseCIDR(addr.String())
			if err == nil && (local == nil || local.Equal(ip)) && subnet.Contains(peer) {
				return true
			}
		}
	}
	return false
}
