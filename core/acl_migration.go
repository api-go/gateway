package gateway

import (
	"errors"
	"fmt"
	"github.com/api-go/file"
	"path/filepath"
)

// A protected scope denied requests that failed every grant. Passing a grant
// skips only that denial, never a second scope or a later ordered rule.
func orderedACL(rows []ACLRule) ([]ACLRule, bool) {
	first := make([]ACLRule, 0, len(rows))
	for _, r := range rows {
		if r.Action != "" {
			continue
		}
		r.Action = "deny"
		r.Conditions, r.Except = r.Scope, r.Allow
		r.Scope, r.Allow = nil, nil
		first = append(first, r)
	}
	if len(first) == 0 {
		return rows, false
	}
	for _, r := range rows {
		if r.Action != "" {
			first = append(first, r)
		}
	}
	return first, true
}

func (m *Manager) migrateACLState() error {
	next := cloneState(m.state)
	changed := false
	convert := func(rows *[]ACLRule) error {
		ordered, ok := orderedACL(*rows)
		if !ok {
			return nil
		}
		if err := validateACL(*rows); err != nil {
			return err
		}
		if _, err := compileACL(ordered); err != nil {
			return err
		}
		*rows = ordered
		changed = true
		return nil
	}
	record := func(r *HostRecord) error {
		if err := convert(&r.Draft.ACL); err != nil {
			return err
		}
		if r.Current != nil {
			if err := convert(&r.Current.ACL); err != nil {
				return err
			}
		}
		for i := range r.History {
			if err := convert(&r.History[i].Host.ACL); err != nil {
				return err
			}
		}
		return nil
	}
	for id, r := range next.Hosts {
		if err := record(&r); err != nil {
			return fmt.Errorf("ACL migration %s: %w", id, err)
		}
		next.Hosts[id] = r
	}
	for id, d := range next.Trash {
		if err := record(&d.Record); err != nil {
			return err
		}
		next.Trash[id] = d
	}
	if err := convert(&next.Forward.ACL); err != nil {
		return err
	}
	if !changed {
		return nil
	}
	// A disconnected replica must not overwrite the shared state from its cache.
	if m.rd != nil && m.status.Error != "" {
		return nil
	}
	name := filepath.Join(m.config.DataDir, fmt.Sprintf("before-ordered-acl-%d.json", m.state.Revision))
	if !file.Exists(name) {
		if err := privateWrite(name, []byte(m.raw)); err != nil {
			return err
		}
	}
	addAudit(&next, Event{Type: "acl", Action: "migrate-ordered", Actor: "system"})
	err := m.saveLocked(next)
	if errors.Is(err, ErrConflict) {
		return m.loadLocked()
	}
	return err
}
