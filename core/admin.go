package gateway

import (
	"crypto/subtle"
	"embed"
	"errors"
	"fmt"
	"github.com/api-go/cast"
	"github.com/api-go/encoding"
	gohttp "github.com/api-go/http"
	"github.com/api-go/safe"
	"github.com/api-go/service"
	"golang.org/x/crypto/bcrypt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"
)

//go:embed web/*
var adminFiles embed.FS

type adminSession struct {
	User    string
	Hash    string
	CSRF    string
	Expires time.Time
}
type loginInput struct {
	Password string
}
type editInput struct {
	Host        Host
	Revision    int64
	Version     int64
	Certificate string
	Key         string
}

func writeJSON(writer http.ResponseWriter, status int, value any) {
	encoded, err := cast.ToJSONBytes(value)
	if err != nil {
		http.Error(writer, "serialization failed", 500)
		return
	}
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.WriteHeader(status)
	writer.Write(encoded)
}
func readJSON(writer http.ResponseWriter, request *http.Request, value any) error {
	if !strings.HasPrefix(request.Header.Get("Content-Type"), "application/json") {
		return fmt.Errorf("application/json required")
	}
	request.Body = http.MaxBytesReader(writer, request.Body, 1<<20)
	defer request.Body.Close()
	data, err := io.ReadAll(request.Body)
	if err != nil {
		return err
	}
	defer safe.ZeroMemory(data)
	return cast.UnmarshalJSON(data, value)
}
func sameOrigin(request *http.Request) bool {
	return gohttp.RequestExternalAddress(request).SameOrigin(request.Header)
}
func (m *Manager) login(writer http.ResponseWriter, request *http.Request) {
	if request.Method != "POST" || !sameOrigin(request) {
		http.Error(writer, "forbidden", 403)
		return
	}
	ip, _, _ := net.SplitHostPort(request.RemoteAddr)
	limit := &compiledLimit{rule: LimitRule{PeriodSeconds: 60, Requests: 20, Scope: "node"}}
	count, _, err := m.loginLimiter.check(limit, ip, time.Now())
	if err != nil || count > 20 {
		http.Error(writer, "login rate exceeded", 429)
		return
	}
	var input loginInput
	if err := readJSON(writer, request, &input); err != nil {
		http.Error(writer, err.Error(), 400)
		return
	}
	if len(input.Password) > 72 {
		http.Error(writer, "invalid credentials", 401)
		return
	}
	hash, err := m.adminHash()
	if err != nil {
		http.Error(writer, "credential store unavailable", 503)
		return
	}
	if hash == "" {
		http.Error(writer, "administrator password not set; run gateway admin-password", 423)
		return
	}
	password := []byte(input.Password)
	defer safe.ZeroMemory(password)
	if bcrypt.CompareHashAndPassword([]byte(hash), password) != nil {
		http.Error(writer, "invalid credentials", 401)
		return
	}
	token := encoding.Hex(safe.MakeSafeToken(32))
	session := adminSession{User: "admin", Hash: hash, CSRF: encoding.Hex(safe.MakeSafeToken(24)), Expires: time.Now().Add(8 * time.Hour)}
	if err := m.storeAdminSession(token, session); err != nil {
		http.Error(writer, "session store unavailable", 503)
		return
	}
	http.SetCookie(writer, &http.Cookie{Name: "gateway-admin", Value: token, HttpOnly: true, Secure: gohttp.RequestExternalAddress(request).IsHTTPS(), SameSite: http.SameSiteStrictMode, Path: "/", MaxAge: 28800})
	writeJSON(writer, 200, map[string]any{"csrf": session.CSRF})
}
func (m *Manager) authenticate(request *http.Request) (adminSession, bool) {
	cookie, err := request.Cookie("gateway-admin")
	if err != nil {
		return adminSession{}, false
	}
	session, err := m.readAdminSession(cookie.Value)
	if err != nil || time.Now().After(session.Expires) {
		m.deleteAdminSession(cookie.Value)
		return adminSession{}, false
	}
	hash, err := m.adminHash()
	if err != nil || hash == "" || subtle.ConstantTimeCompare([]byte(hash), []byte(session.Hash)) != 1 {
		m.deleteAdminSession(cookie.Value)
		return adminSession{}, false
	}
	return session, true
}

func (m *Manager) AdminHandler() http.Handler {
	assets, _ := fs.Sub(adminFiles, "web")
	static := http.FileServer(http.FS(assets))
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if address := m.adminExternalAddress.Prepare(request); address.Err != nil {
			http.Error(writer, "invalid external address", http.StatusBadRequest)
			return
		}

		writer.Header().Set("Cache-Control", "no-store")
		writer.Header().Set("X-Content-Type-Options", "nosniff")
		writer.Header().Set("X-Frame-Options", "DENY")
		writer.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; font-src 'self' data:; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		if request.URL.Path == affinityPeerPath {
			m.handleAffinityPeer(writer, request)
			return
		}
		if !m.allowDirectAdministration(request) {
			http.Error(writer, "access denied", http.StatusForbidden)
			return
		}
		if !strings.HasPrefix(request.URL.Path, "/api/") && serveAdminAsset(writer, request) {
			return
		}
		if strings.HasPrefix(request.URL.Path, deploymentInstallRoute) || strings.HasPrefix(request.URL.Path, deploymentEnrollmentRoute) {
			m.handleDeploymentInstall(writer, request)
			return
		}
		if strings.HasPrefix(request.URL.Path, "/api/v1/") {
			m.handleMachineAPI(writer, request)
			return
		}
		if !strings.HasPrefix(request.URL.Path, "/api/") {
			static.ServeHTTP(writer, request)
			return
		}
		if request.URL.Path == "/api/login" {
			m.login(writer, request)
			return
		}
		session, ok := m.authenticate(request)
		if !ok {
			http.Error(writer, "login required", 401)
			return
		}
		if request.Method != "GET" {
			csrf := request.Header.Get("X-CSRF-Token")
			if !sameOrigin(request) || subtle.ConstantTimeCompare([]byte(csrf), []byte(session.CSRF)) != 1 {
				http.Error(writer, "invalid CSRF token", 403)
				return
			}

		}
		switch request.URL.Path {
		case "/api/session":
			if request.Method != "GET" {
				http.Error(writer, "method not allowed", 405)
				return
			}
			writeJSON(writer, 200, map[string]any{"csrf": session.CSRF})
			return
		case "/api/logout":
			if request.Method != "POST" {
				http.Error(writer, "method not allowed", 405)
				return
			}
			cookie, _ := request.Cookie("gateway-admin")
			if err := m.deleteAdminSession(cookie.Value); err != nil {
				http.Error(writer, "session store unavailable", 503)
				return
			}
			http.SetCookie(writer, &http.Cookie{Name: "gateway-admin", Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
			writeJSON(writer, 200, map[string]bool{"ok": true})
			return
		}
		m.handleAdminAPI(writer, request, session.User)
	})
}

func (m *Manager) allowDirectAdministration(request *http.Request) bool {
	active := m.active.Load()
	if active == nil {
		return true
	}
	// Use the socket destination so changing the Host header cannot bypass its ACL.
	check := func(host string) bool {
		ip := net.ParseIP(strings.Trim(host, "[]"))
		if ip == nil {
			return true
		}
		acl := active.adminIPACL[ip.String()]
		return acl == nil || acl.Evaluate(service.NewRequest(request)).Allowed
	}
	if addr, ok := request.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		if local, port, err := net.SplitHostPort(addr.String()); err == nil {
			if !check(local) {
				return false
			}
			remote, _, _ := net.SplitHostPort(request.RemoteAddr)
			if !(net.ParseIP(local).IsLoopback() && net.ParseIP(remote).IsLoopback()) {
				if acl := active.adminPortACL[port]; acl != nil && !acl.Evaluate(service.NewRequest(request)).Allowed {
					return false
				}
			}
		}
	}
	return check(normalizedHost(request.Host))
}

func (m *Manager) handleAdminAPI(writer http.ResponseWriter, request *http.Request, actor string) {
	if strings.HasPrefix(request.URL.Path, deploymentChunkRoute) {
		m.handleDeploymentChunkUpload(writer, request)
		return
	}
	switch request.URL.Path {
	case "/api/operational-status":
		m.handleOperationalStatus(writer, request)
		return
	case "/api/log-collector", "/api/log-collector/events", "/api/log-collector/topology", "/api/log-collector/topology-stream", "/api/log-collector/rebuild", "/api/log-collector/recent", "/api/log-collector/tail", "/api/log-collector/refresh":
		m.handleLogCollector(writer, request)
		return
	case "/api/deployment/resources":
		m.handleDeploymentResources(writer, request)
		return
	case "/api/deployment", "/api/deployment/nodes", "/api/deployment/nodes/install", "/api/deployment/nodes/name", "/api/deployment/nodes/capacity", "/api/deployment/relations", "/api/deployment/nodes/port", "/api/deployment/nodes/check", "/api/deployment/apps", "/api/deployment/publish":
		m.handleDeploymentAdmin(writer, request)
		return
	case "/api/deployment/versions", "/api/deployment/versions/diff":
		m.handleDeploymentVersion(writer, request)
		return
	case "/api/keys", "/api/keys/create", "/api/keys/update", "/api/keys/revoke", "/api/keys/copy":
		m.handleAPIKeys(writer, request, actor)
		return
	case "/api/hosts", "/api/trash":
		if request.Method != "GET" {
			http.Error(writer, "method not allowed", 405)
			return
		}
		if err := m.Reconcile(); err != nil {
			http.Error(writer, "configuration store unavailable", 503)
			return
		}
		if request.URL.Path == "/api/trash" {
			writeJSON(writer, 200, m.Trash())
		} else if request.URL.Query().Get("view") == "names" {
			type hostName struct {
				ID, Name string
				Domains  []string
			}
			type row struct{ Draft hostName }
			m.mu.Lock()
			names := make([]row, 0, len(m.state.Hosts))
			for _, record := range m.state.Hosts {
				h := record.Draft
				names = append(names, row{hostName{h.ID, h.Name, h.Domains}})
			}
			m.mu.Unlock()
			sort.Slice(names, func(i, j int) bool { return names[i].Draft.ID < names[j].Draft.ID })
			writeAdminView(writer, request, names)
		} else {
			writeAdminView(writer, request, m.Hosts())
		}
		return
	case "/api/certificates", "/api/acme", "/api/certificates/save", "/api/certificates/delete", "/api/certificates/issue":
		m.handleCertificateLibrary(writer, request, actor)
		return
	case "/api/events":
		if request.Method != "GET" {
			http.Error(writer, "method not allowed", 405)
			return
		}
		writeAdminView(writer, request, m.Events())
		return
	case "/api/nodes":
		if request.Method != "GET" {
			http.Error(writer, "method not allowed", 405)
			return
		}
		writeJSON(writer, 200, m.Nodes())
		return
	case "/api/services":
		if request.Method != "GET" {
			http.Error(writer, "method not allowed", 405)
			return
		}
		writeJSON(writer, 200, m.Services())
		return
	case "/api/settings":
		if request.Method != "GET" {
			http.Error(writer, "method not allowed", 405)
			return
		}
		writeJSON(writer, 200, m.Settings())
		return
	case "/api/dns":
		m.dnsAPI(writer, request, actor)
		return
	case "/api/layer4":
		m.layer4API(writer, request, actor)
		return
	case "/api/forward":
		m.forwardAPI(writer, request, actor)
		return
	case "/api/export":
		if request.Method != "GET" {
			http.Error(writer, "method not allowed", 405)
			return
		}
		writer.Header().Set("Content-Disposition", "attachment; filename=gateway-hosts.json")
		writeJSON(writer, 200, m.Hosts())
		return
	case "/api/registry":
		if request.Method != "GET" {
			http.Error(writer, "method not allowed", 405)
			return
		}
		result, err := m.registryView()
		if err != nil {
			http.Error(writer, "registry unavailable", 503)
			return
		}
		writeJSON(writer, 200, result)
		return
	case "/api/monitor-status", "/api/monitor-history", "/api/monitor-matrix":
		m.handleMonitor(writer, request, nil)
		return
	case "/api/alerts/test":
		m.handleAlertTest(writer, request)
		return
	case "/api/alerts", "/api/alerts/save", "/api/alerts/delete":
		m.handleAlertChannels(writer, request, actor)
		return
	case "/api/check-host":
		if request.Method != "POST" {
			http.Error(writer, "method not allowed", 405)
			return
		}
		var input editInput
		if err := readJSON(writer, request, &input); err != nil {
			http.Error(writer, err.Error(), 400)
			return
		}
		if err := m.CheckHost(input.Host); err != nil {
			writeJSON(writer, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(writer, 200, map[string]any{"valid": true})
		return
	case "/api/upstream-test":
		m.handleUpstreamTest(writer, request)
		return
	case "/api/monitor-test":
		m.handleMonitorTest(writer, request)
		return
	case "/api/preview":
		m.handlePreview(writer, request)
		return
	}
	if request.Method != "POST" {
		http.Error(writer, "method not allowed", 405)
		return
	}
	var input editInput
	if err := readJSON(writer, request, &input); err != nil {
		http.Error(writer, err.Error(), 400)
		return
	}
	var result any
	var err error
	switch request.URL.Path {
	case "/api/draft":
		result, err = m.SaveDraft(input.Host, input.Revision, actor)
	case "/api/publish":
		result, err = m.Publish(input.Host.ID, input.Revision, actor)
	case "/api/rollback":
		result, err = m.Rollback(input.Host.ID, input.Version, input.Revision, actor)
	case "/api/delete":
		err = m.Delete(input.Host.ID, input.Revision, actor)
		result = map[string]bool{"ok": err == nil}
	case "/api/restore":
		result, err = m.Restore(input.Host.ID, input.Revision, actor)
	case "/api/purge":
		err = m.Purge(input.Host.ID, input.Revision, actor)
		result = map[string]bool{"ok": err == nil}
	case "/api/certificate":
		result, err = m.SetCertificate(input.Host.ID, input.Revision, input.Certificate, []byte(input.Key), actor)
	default:
		http.NotFound(writer, request)
		return
	}
	if err != nil {
		status := 400
		if errors.Is(err, ErrConflict) {
			status = 409
		}
		writeJSON(writer, status, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(writer, 200, result)
}
