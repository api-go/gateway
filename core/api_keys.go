package gateway

import (
	"crypto/subtle"
	"errors"
	"fmt"
	goCrypto "github.com/api-go/crypto"
	"github.com/api-go/encoding"
	"github.com/api-go/safe"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"
)

// APIKey stores authorization metadata, an authentication digest and the encrypted token.
type APIKey struct {
	ID          string
	Name        string
	Permissions []string
	HostIDs     []string // Explicit IDs; ["*"] grants all Hosts, including new IDs.
	Expires     time.Time
	LastUsed    time.Time // Last successful authentication on this node; not persisted.
	Created     time.Time
	Hash        string
	SealedToken string
	Copyable    bool // Set only in management responses.
}
type apiKeyInput struct {
	Name        string
	Permissions []string
	HostIDs     []string
	Expires     time.Time
	ID          string
	Revision    int64
}

func (m *Manager) handleAPIKeys(w http.ResponseWriter, r *http.Request, actor string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.loadLocked(); err != nil {
		http.Error(w, "credential store unavailable", 503)
		return
	}
	if r.Method == "GET" && r.URL.Path == "/api/keys" {
		entries := []APIKey{}
		for _, key := range m.state.APIKeys {
			key.LastUsed = m.keyUsage[key.ID]
			entries = append(entries, publicAPIKey(key))
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Created.Before(entries[j].Created) })
		writeJSON(w, 200, map[string]any{"keys": entries, "revision": m.state.Revision})
		return
	}
	if r.Method != "POST" {
		http.Error(w, "method not allowed", 405)
		return
	}
	var input apiKeyInput
	if err := readJSON(w, r, &input); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	if r.URL.Path == "/api/keys/copy" {
		m.copyAPIKeyLocked(w, r, input.ID)
		return
	}
	if input.Revision != m.state.Revision {
		http.Error(w, ErrConflict.Error(), 409)
		return
	}
	next := cloneState(m.state)
	if next.APIKeys == nil {
		next.APIKeys = map[string]APIKey{}
	}
	var token string
	var entry APIKey
	switch r.URL.Path {
	case "/api/keys/create", "/api/keys/update":
		if len(input.Permissions) == 0 || len(input.Permissions) > 7 || len(input.HostIDs) == 0 || len(input.HostIDs) > 100 {
			http.Error(w, "invalid API key settings", 400)
			return
		}
		for _, permission := range input.Permissions {
			if !slices.Contains([]string{"read", "draft", "publish", "delete", "admin", "write", "logs"}, permission) {
				http.Error(w, "invalid permission", 400)
				return
			}
		}
		if slices.Contains(input.Permissions, "admin") && !slices.Contains(input.HostIDs, "*") {
			http.Error(w, "admin permission requires wildcard Host scope", 400)
			return
		}
		for _, id := range input.HostIDs {
			if id == "" || len(id) > 80 || (id != "*" && strings.ContainsAny(id, "/:* \t\r\n")) {
				http.Error(w, "invalid Host ID", 400)
				return
			}
		}
		if r.URL.Path == "/api/keys/update" {
			var exists bool
			entry, exists = next.APIKeys[input.ID]
			if !exists {
				http.NotFound(w, r)
				return
			}
			entry.Permissions = input.Permissions
			entry.HostIDs = input.HostIDs
			next.APIKeys[entry.ID] = entry
			break
		}
		if len(next.APIKeys) >= 100 || strings.TrimSpace(input.Name) == "" || len(input.Name) > 100 || (apiKeyHasExpiry(input.Expires) && !input.Expires.After(time.Now())) {
			http.Error(w, "invalid API key settings", 400)
			return
		}
		id := encoding.Hex(safe.MakeSafeToken(12))
		secret := safe.MakeSafeToken(32)
		defer safe.ZeroMemory(secret)
		token = "gw_" + id + "_" + encoding.Hex(secret)
		raw := []byte(token)
		defer safe.ZeroMemory(raw)
		sealed, err := m.seal(raw)
		if err != nil {
			http.Error(w, "credential encryption unavailable", 503)
			return
		}
		entry = APIKey{SealedToken: sealed, ID: id, Name: strings.TrimSpace(input.Name), Permissions: input.Permissions, HostIDs: input.HostIDs, Expires: input.Expires, Created: time.Now(), Hash: goCrypto.SHA256ToHex(raw)}
		next.APIKeys[id] = entry
	case "/api/keys/revoke":
		var exists bool
		entry, exists = next.APIKeys[input.ID]
		if !exists {
			http.NotFound(w, r)
			return
		}
		delete(next.APIKeys, input.ID)
	default:
		http.NotFound(w, r)
		return
	}
	addAudit(&next, Event{Type: "api-key", Action: strings.TrimPrefix(r.URL.Path, "/api/keys/"), Actor: actor, Message: entry.ID + " " + entry.Name})
	if err := m.saveLocked(next); err != nil {
		status := 503
		if errors.Is(err, ErrConflict) {
			status = 409
		}
		http.Error(w, err.Error(), status)
		return
	}
	if r.URL.Path == "/api/keys/revoke" {
		delete(m.keyUsage, input.ID)
	}
	writeJSON(w, 200, map[string]any{"key": publicAPIKey(entry), "token": token, "revision": m.state.Revision})
}
func publicAPIKey(key APIKey) APIKey {
	key.Copyable = key.SealedToken != ""
	key.Hash = ""
	key.SealedToken = ""
	return key
}

func (m *Manager) copyAPIKeyLocked(w http.ResponseWriter, r *http.Request, id string) {
	key, exists := m.state.APIKeys[id]
	if !exists {
		http.NotFound(w, r)
		return
	}
	if key.SealedToken == "" {
		http.Error(w, "API key is not available for copying", 409)
		return
	}
	raw, err := m.open(key.SealedToken)
	if err != nil {
		http.Error(w, "credential decryption unavailable", 503)
		return
	}
	defer safe.ZeroMemory(raw)
	if subtle.ConstantTimeCompare([]byte(goCrypto.SHA256ToHex(raw)), []byte(key.Hash)) != 1 {
		http.Error(w, "credential verification failed", 503)
		return
	}
	writeJSON(w, 200, map[string]string{"token": string(raw)})
}

func keyAllows(key APIKey, permission, id string) bool {
	allowed := slices.Contains(key.Permissions, permission)
	if permission == "draft" || permission == "publish" {
		allowed = allowed || slices.Contains(key.Permissions, "write")
	}
	return allowed && (slices.Contains(key.HostIDs, "*") || slices.Contains(key.HostIDs, id))
}
func (m *Manager) machineKey(r *http.Request) (APIKey, error) {
	value := r.Header.Get("Authorization")
	if !strings.HasPrefix(value, "Bearer gw_") || len(value) > 200 {
		return APIKey{}, fmt.Errorf("invalid API key")
	}
	token := strings.TrimPrefix(value, "Bearer ")
	parts := strings.Split(token, "_")
	if len(parts) != 3 {
		return APIKey{}, fmt.Errorf("invalid API key")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	// Always check authoritative state: a retained cache must never resurrect a revoked key.
	if err := m.loadLocked(); err != nil {
		return APIKey{}, err
	}
	key, exists := m.state.APIKeys[parts[1]]
	raw := []byte(token)
	defer safe.ZeroMemory(raw)
	hash := goCrypto.SHA256ToHex(raw)
	if !exists || subtle.ConstantTimeCompare([]byte(hash), []byte(key.Hash)) != 1 || (apiKeyHasExpiry(key.Expires) && !time.Now().Before(key.Expires)) {
		return APIKey{}, fmt.Errorf("invalid API key")
	}
	if m.keyUsage == nil {
		m.keyUsage = map[string]time.Time{}
	}
	for id := range m.keyUsage {
		if _, exists := m.state.APIKeys[id]; !exists {
			delete(m.keyUsage, id)
		}
	}
	m.keyUsage[key.ID] = time.Now()
	return key, nil
}
func (m *Manager) handleMachineAPI(w http.ResponseWriter, r *http.Request) {
	key, err := m.machineKey(r)
	if err != nil {
		http.Error(w, "API key unavailable or invalid", 401)
		return
	}
	action := strings.TrimPrefix(r.URL.Path, "/api/v1/")
	if action == "log-collector/recent" || action == "log-collector/tail" {
		if r.Method != "GET" {
			http.Error(w, "method not allowed", 405)
			return
		}
		if !slices.Contains(key.Permissions, "logs") && !keyAllows(key, "admin", "*") {
			http.Error(w, "permission denied", 403)
			return
		}
		m.recentApplicationLogs(w, r, &key)
		return
	}
	actor := "api-key:" + key.ID
	if keyAllows(key, "admin", "*") {
		request := r.Clone(r.Context())
		request.URL.Path = "/api/" + action
		m.handleAdminAPI(w, request, actor)
		return
	}
	switch action {
	case "monitor-status", "monitor-history", "monitor-matrix":
		if !slices.Contains(key.Permissions, "read") {
			http.Error(w, "permission denied", 403)
			return
		}
		m.handleMonitor(w, r, func(id string) bool { return id != "" && keyAllows(key, "read", id) })
		return
	case "dns", "layer4", "forward", "keys", "keys/create", "keys/update", "keys/revoke", "keys/copy", "certificates", "acme", "certificates/save", "certificates/delete", "certificates/issue",
		"events", "services", "settings", "export", "registry", "alerts", "alerts/save", "alerts/delete", "alerts/test",
		"check-host", "upstream-test", "monitor-test", "certificate":
		http.Error(w, "admin permission required", 403)
		return
	}
	if r.Method == "GET" && (action == "hosts" || action == "trash") {
		if !slices.Contains(key.Permissions, "read") {
			http.Error(w, "permission denied", 403)
			return
		}
		if err := m.Reconcile(); err != nil {
			http.Error(w, "configuration store unavailable", 503)
			return
		}
		if action == "trash" {
			items := []DeletedHost{}
			for _, item := range m.Trash() {
				if keyAllows(key, "read", item.Record.Draft.ID) {
					items = append(items, item)
				}
			}
			writeJSON(w, 200, items)
			return
		}
		records := []HostRecord{}
		for _, record := range m.Hosts() {
			if keyAllows(key, "read", record.Draft.ID) {
				records = append(records, record)
			}
		}
		writeJSON(w, 200, records)
		return
	}
	if r.Method == "GET" && action == "nodes" {
		if !slices.Contains(key.Permissions, "read") {
			http.Error(w, "permission denied", 403)
			return
		}
		nodes := m.Nodes()
		for i := range nodes {
			versions := map[string]int64{}
			for id, v := range nodes[i].Versions {
				if keyAllows(key, "read", id) {
					versions[id] = v
				}
			}
			nodes[i].Versions = versions
			nodes[i].Transports = nil
		}
		writeJSON(w, 200, nodes)
		return
	}
	permission := map[string]string{"draft": "draft", "preview": "draft", "publish": "publish", "rollback": "publish", "delete": "delete", "restore": "publish", "purge": "delete"}[action]
	if permission == "" {
		http.NotFound(w, r)
		return
	}
	if r.Method != "POST" {
		http.Error(w, "method not allowed", 405)
		return
	}
	var input editInput
	var preview PreviewInput
	if action == "preview" {
		err = readJSON(w, r, &preview)
		input.Host = preview.Host
	} else {
		err = readJSON(w, r, &input)
	}
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	if !keyAllows(key, permission, input.Host.ID) {
		http.Error(w, "permission denied", 403)
		return
	}
	if action == "preview" {
		m.mu.Lock()
		previous := m.state.Hosts[input.Host.ID].Draft
		m.mu.Unlock()
		if !sameProxyScripts(input.Host, previous) || !sameACLScripts(input.Host.ACL, previous.ACL) || !sameForward(previous, input.Host) {
			http.Error(w, "administrator permission required for proxy preview changes", 403)
			return
		}
	}
	// Host-scoped keys do not acquire the former admin-only proxy controls
	// through draft edits, publishing, history or trash restoration.
	if action != "preview" {
		m.mu.Lock()
		record := m.state.Hosts[input.Host.ID]
		if action == "restore" {
			record = m.state.Trash[input.Host.ID].Record
		}
		restricted := false
		switch action {
		case "draft":
			restricted = !sameForward(record.Draft, input.Host)
		case "publish":
			current := Host{}
			if record.Current != nil {
				current = *record.Current
			}
			restricted = !sameForward(current, record.Draft)
		case "rollback":
			for _, v := range record.History {
				if v.Version == input.Version && (!sameForward(record.Draft, v.Host) || record.Current == nil || !sameForward(*record.Current, v.Host)) {
					restricted = true
				}
			}
		case "restore":
			restricted = record.Current != nil && record.Current.Forward != nil && record.Current.Forward.Enabled
		}
		m.mu.Unlock()
		if restricted {
			http.Error(w, "administrator permission required for proxy configuration", http.StatusForbidden)
			return
		}
	}
	var result any
	switch action {
	case "draft":
		m.mu.Lock()
		previous := m.state.Hosts[input.Host.ID].Draft
		m.mu.Unlock()
		if !sameProxyScripts(input.Host, previous) || !sameACLScripts(input.Host.ACL, previous.ACL) || input.Host.Monitor.CheckScript != previous.Monitor.CheckScript || !slices.Equal(input.Host.Monitor.ChannelIDs, previous.Monitor.ChannelIDs) {
			http.Error(w, "only administrator sessions may edit ACL/monitor scripts and alarm bindings", 403)
			return
		}
		if previous.Monitor.SealedHeaders != "" && monitorRouteFingerprint(input.Host) != monitorRouteFingerprint(previous) && input.Host.Monitor.Headers == nil && !input.Host.Monitor.ClearHeaders {
			http.Error(w, "changing routing requires explicitly clearing or replacing saved monitor credentials", 403)
			return
		}

		result, err = m.SaveDraft(input.Host, input.Revision, actor)
	case "preview":
		result, err = m.Preview(preview)
	case "publish":
		result, err = m.Publish(input.Host.ID, input.Revision, actor)
	case "rollback":
		result, err = m.Rollback(input.Host.ID, input.Version, input.Revision, actor)
	case "restore":
		result, err = m.Restore(input.Host.ID, input.Revision, actor)
	case "purge":
		err = m.Purge(input.Host.ID, input.Revision, actor)
		result = map[string]bool{"ok": err == nil}
	case "delete":
		err = m.Delete(input.Host.ID, input.Revision, actor)
		result = map[string]bool{"ok": err == nil}
	}
	if err != nil {
		status := 400
		if errors.Is(err, ErrConflict) {
			status = 409
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, result)
}

// Legacy cast snapshots store zero times without an offset. Parsing in a local
// timezone gives that sentinel a historical offset, so time.Time.IsZero alone
// incorrectly expires permanent keys. Both a zero instant and the legacy exact
// zero wall-clock mean unset; genuine nonzero expiry times remain effective.
func apiKeyHasExpiry(t time.Time) bool {
	return !t.IsZero() && !(t.Year() == 1 && t.Month() == time.January && t.Day() == 1 && t.Hour() == 0 && t.Minute() == 0 && t.Second() == 0 && t.Nanosecond() == 0)
}

func (m *Manager) keyAllowsApplicationLogs(key APIKey, app deploymentApp) bool {
	if keyAllows(key, "admin", "*") || keyAllows(key, "logs", "*") {
		return true
	}
	for _, record := range m.Hosts() {
		host := record.Current
		if host == nil || !host.Enabled || !keyAllows(key, "logs", host.ID) {
			continue
		}
		services := deploymentHostServices(host)
		if services[app.ID] || (app.Service != "" && services[app.Service]) {
			return true
		}
	}
	return false
}

func sameProxyScripts(a, b Host) bool {
	scripts := func(h Host) []string {
		var v []string
		for i, r := range h.Proxies {
			if r.Match != nil && r.Match.Script != "" {
				v = append(v, fmt.Sprint(i, "/", r.Path, "/", r.To, "/", r.Match.Script))
			}
		}
		return v
	}
	return slices.Equal(scripts(a), scripts(b))
}
func sameForward(a, b Host) bool {
	if a.Forward != nil && a.Forward.Enabled && a.Forward.serviceRoutes() && (a.ForwardDefaultAction != b.ForwardDefaultAction || !reflect.DeepEqual(a.accessRules(true), b.accessRules(true)) || !reflect.DeepEqual(a.quotas(true), b.quotas(true))) {
		return false
	}
	return reflect.DeepEqual(a.Forward, b.Forward) && (a.Forward == nil || !a.Forward.Enabled || (a.Enabled == b.Enabled && slices.Equal(a.Domains, b.Domains) && a.HTTPS.Mode == b.HTTPS.Mode))
}
