package gateway

import (
	"fmt"
	"github.com/api-go/cast"
	"net"
	"sort"
	"time"

	"github.com/api-go/js"
	"github.com/api-go/service"
)

// ACLRule is evaluated in list order. A matching exception skips this row.
type ACLRule struct {
	Direction string
	ID        string
	Enabled   bool
	Scope     []MatchCondition
	Allow     []ACLGrant // OR; conditions within each grant are ANDed.
	Mode      string     // enforce (default) or observe

	Except     []ACLGrant
	Name       string
	Conditions []MatchCondition
	Action     string
	Script     string
	TimeoutMS  int
}

// ACLGrant is one independent way to enter a protected scope. Script is an
// optional additional predicate; errors never grant access.
type ACLGrant struct {
	Conditions []MatchCondition
	Script     string
	TimeoutMS  int // default 10; 1–100
}

type ACLDecision struct {
	RuleID   string
	Allowed  bool
	Observed bool
	Error    string
}

// ACL is an immutable, concurrency-safe compiled access policy. Construct once
// per configuration revision and reuse across requests. No match allows access.
type ACL struct{ rules compiledACL }

// NewACL validates and compiles rules without contacting upstreams.
func NewACL(rules []ACLRule) (*ACL, error) { return NewACLWithDefault(rules, "allow") }
func NewACLWithDefault(rules []ACLRule, fallback string) (*ACL, error) {
	// Own condition slices so caller changes cannot affect the published matcher.
	owned := make([]ACLRule, len(rules))
	for i, rule := range rules {
		owned[i] = rule
		owned[i].Conditions = append([]MatchCondition(nil), rule.Conditions...)
		owned[i].Scope = append([]MatchCondition(nil), rule.Scope...)
		owned[i].Except = append([]ACLGrant(nil), rule.Except...)
		for j, g := range rule.Except {
			owned[i].Except[j].Conditions = append([]MatchCondition(nil), g.Conditions...)
		}
		owned[i].Allow = make([]ACLGrant, len(rule.Allow))
		for j, grant := range rule.Allow {
			owned[i].Allow[j] = grant
			owned[i].Allow[j].Conditions = append([]MatchCondition(nil), grant.Conditions...)
		}
	}
	compiled, err := compileACL(owned, fallback)
	if err != nil {
		return nil, err
	}
	return &ACL{rules: compiled}, nil
}

// Evaluate returns the enforced decision; observe rules never reject traffic.
// Evaluation does not consume the request body or modify request headers.
func (acl *ACL) Evaluate(request *service.Request) ACLDecision {
	return acl.rules.evaluate(request, nil)
}

type compiledACLRule struct {
	rule    ACLRule
	matcher *aclConditions
	pool    *js.Pool
	grants  []compiledACLGrant
}
type compiledACL []compiledACLRule

type compiledACLGrant struct {
	matcher   *aclConditions
	pool      *js.Pool
	timeoutMS int
}

type aclConditions struct {
	required     *compiledLimit
	alternatives [][]*compiledLimit
}

func (c *aclConditions) matches(r *service.Request) bool {
	if !c.required.matches(r) {
		return false
	}
groups:
	for _, group := range c.alternatives {
		for _, m := range group {
			if m.matches(r) {
				continue groups
			}
		}
		return false
	}
	return true
}
func aclMatcher(id string, conditions []MatchCondition) (*aclConditions, error) {
	if len(conditions) > 20 {
		return nil, fmt.Errorf("ACL supports at most 20 conditions per group")
	}
	var c aclConditions
	var required []MatchCondition
	for _, condition := range conditions {
		if len(condition.AdditionalValues) == 0 {
			required = append(required, condition)
			continue
		}
		if len(condition.AdditionalValues) > 99 || condition.Operator == "exists" {
			return nil, fmt.Errorf("invalid additional ACL values")
		}
		values := append([]string{condition.Value}, condition.AdditionalValues...)
		condition.AdditionalValues = nil
		var alternatives []*compiledLimit
		for _, v := range values {
			condition.Value = v
			m, err := singleACLMatcher(id, []MatchCondition{condition})
			if err != nil {
				return nil, err
			}
			alternatives = append(alternatives, m)
		}
		c.alternatives = append(c.alternatives, alternatives)
	}
	var err error
	c.required, err = singleACLMatcher(id, required)
	return &c, err
}
func singleACLMatcher(id string, conditions []MatchCondition) (*compiledLimit, error) {
	if id == "" {
		id = "acl"
	}
	normalized := append([]MatchCondition(nil), conditions...)
	for index, condition := range normalized {
		if condition.Source == "ip" && condition.Operator == "equals" {
			ip := net.ParseIP(condition.Value)
			if ip == nil {
				return nil, fmt.Errorf("invalid ACL IP address")
			}
			normalized[index].Value = ip.String()
		}
	}
	return compileLimit(LimitRule{ID: id, Conditions: normalized, Requests: 1, PeriodSeconds: 1})
}
func orderedRow(rule ACLRule) bool {
	return rule.Action != "" || len(rule.Conditions) > 0 || rule.Script != "" || rule.TimeoutMS != 0
}
func validateACL(rules []ACLRule) error {
	for _, r := range rules {
		if !validDirection(r.Direction) {
			return fmt.Errorf("invalid ACL direction")
		}
	}
	if len(rules) > 100 {
		return fmt.Errorf("ACL supports at most 100 rules")
	}
	ids := map[string]bool{}
	for _, rule := range rules {
		if len(rule.ID) > 80 || rule.ID != "" && ids[rule.ID] {
			return fmt.Errorf("ACL IDs must be unique and at most 80 bytes")
		}
		ids[rule.ID] = true
		if rule.Mode != "" && rule.Mode != "enforce" && rule.Mode != "observe" {
			return fmt.Errorf("invalid ACL mode")
		}
		if len(rule.Except) > 0 {
			if rule.Action != "deny" || len(rule.Except) > 100 {
				return fmt.Errorf("exceptions require a deny rule and at most 100 alternatives")
			}
			for _, g := range rule.Except {
				if err := validateACLGrant(g, false); err != nil {
					return err
				}
			}
		}
		if orderedRow(rule) {
			if len(rule.Scope) > 0 || len(rule.Allow) > 0 {
				return fmt.Errorf("cannot mix ordered ACL actions with scope/allow")
			}
			if rule.Action != "allow" && rule.Action != "deny" {
				return fmt.Errorf("invalid legacy ACL action")
			}
			if _, err := aclMatcher(rule.ID, rule.Conditions); err != nil {
				return err
			}
			if err := validateACLGrant(ACLGrant{Script: rule.Script, TimeoutMS: rule.TimeoutMS}, true); err != nil {
				return err
			}
			continue
		}
		if _, err := aclMatcher(rule.ID, rule.Scope); err != nil {
			return err
		}
		if len(rule.Allow) > 100 {
			return fmt.Errorf("ACL supports at most 100 allow alternatives per scope")
		}
		for _, grant := range rule.Allow {
			if err := validateACLGrant(grant, false); err != nil {
				return err
			}
		}
	}
	return nil
}
func validateACLGrant(grant ACLGrant, legacy bool) error {
	if !legacy && len(grant.Conditions) == 0 && grant.Script == "" {
		return fmt.Errorf("ACL allow alternative requires conditions or script")
	}
	if grant.TimeoutMS < 0 || grant.TimeoutMS > 100 {
		return fmt.Errorf("ACL timeout must be 1–100 ms or zero for default")
	}
	if _, err := aclMatcher("acl", grant.Conditions); err != nil {
		return err
	}
	return validateCode(grant.Script)
}
func validateDefault(action string) error {
	if action != "" && action != "allow" && action != "deny" {
		return fmt.Errorf("invalid ACL default action")
	}
	return nil
}
func compileACL(rules []ACLRule, defaults ...string) (compiledACL, error) {
	if err := validateACL(rules); err != nil {
		return nil, err
	}
	rules, _ = orderedACL(rules)
	if len(defaults) > 0 {
		if err := validateDefault(defaults[0]); err != nil {
			return nil, err
		}
		if defaults[0] == "deny" {
			rules = append(append([]ACLRule(nil), rules...), ACLRule{Enabled: true, Action: "deny"})
		}
	}
	result := make(compiledACL, 0, len(rules))
	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}
		matcher, err := aclMatcher(rule.ID, rule.Conditions)
		if err != nil {
			return nil, err
		}
		item := compiledACLRule{rule: rule, matcher: matcher}
		if rule.Script != "" {
			item.pool = js.NewPool()
			if err := item.pool.Define("acl", rule.Script, 1); err != nil {
				return nil, err
			}
		}
		for _, grant := range rule.Except {
			matcher, err := aclMatcher(rule.ID, grant.Conditions)
			if err != nil {
				return nil, err
			}
			compiled := compiledACLGrant{matcher: matcher, timeoutMS: grant.TimeoutMS}
			if grant.Script != "" {
				compiled.pool = js.NewPool()
				if err := compiled.pool.Define("acl", grant.Script, 1); err != nil {
					return nil, err
				}
			}
			item.grants = append(item.grants, compiled)
		}
		// OR alternatives have no priority: try native checks before optional JS.
		sort.SliceStable(item.grants, func(i, j int) bool { return item.grants[i].pool == nil && item.grants[j].pool != nil })
		result = append(result, item)
	}
	return result, nil
}
func aclScript(request *service.Request, pool *js.Pool, timeoutMS int) (bool, string) {
	if pool == nil {
		return true, ""
	}
	if timeoutMS == 0 {
		timeoutMS = 10
	}
	headers := request.Request.Header.Clone()
	headers.Del("Proxy-Authorization")
	headers.Del("Access-Token")
	stripForwardContext(headers)
	input := map[string]any{"host": normalizedHost(request.Host), "port": requestValue(request, "port", ""), "proxy": requestValue(request, "proxy", ""), "path": request.URL.Path, "method": request.Method, "ip": request.ClientIp(), "ua": request.UserAgent(), "headers": headers, "session": requestValue(request, "session", "")}
	cookies := map[string]string{}
	for _, cookie := range request.Request.Cookies() {
		cookies[cookie.Name] = cookie.Value
	}
	input["cookies"] = cookies
	value, err := pool.CallContext(request.Context(), "acl", time.Duration(timeoutMS)*time.Millisecond, map[string]any{"SafeMode": true}, input)
	matched, ok := value.(bool)
	if err != nil || !ok {
		return false, "ACL script failed"
	}
	return matched, ""
}
func (rules compiledACL) evaluate(request *service.Request, observe func(ACLDecision)) ACLDecision {
rows:
	for _, item := range rules {
		if !item.matcher.matches(request) {
			continue
		}
		decision := ACLDecision{RuleID: item.rule.ID, Allowed: item.rule.Action == "allow", Observed: item.rule.Mode == "observe"}
		for _, grant := range item.grants {
			if !grant.matcher.matches(request) {
				continue
			}
			ok, reason := aclScript(request, grant.pool, grant.timeoutMS)
			if ok {
				continue rows
			}
			if reason != "" {
				decision.Error = reason
			}
		}
		matched, reason := aclScript(request, item.pool, item.rule.TimeoutMS)
		if decision.Error != "" {
			reason = decision.Error
		}
		if reason != "" {
			decision.Allowed = false
			decision.Error = reason
		} else if !matched {
			continue
		}
		if decision.Observed {
			if observe != nil {
				observe(decision)
			}
			continue
		}
		return decision
	}

	return ACLDecision{Allowed: true}
}

// Keep executable policy under the same administrator boundary as monitor code.
func sameACLScripts(left, right []ACLRule) bool {
	scripts := func(rules []ACLRule) map[string]string {
		result := map[string]string{}
		for _, rule := range rules {
			codes := []string{}
			if rule.Script != "" {
				codes = append(codes, rule.Script)
			}
			for _, grant := range append(append([]ACLGrant(nil), rule.Allow...), rule.Except...) {
				if grant.Script != "" {
					codes = append(codes, grant.Script)
				}
			}
			if len(codes) > 0 {
				sort.Strings(codes)
				encoded, _ := cast.ToJSON(codes)
				result[rule.ID] = encoded
			}
		}
		return result
	}
	a, b := scripts(left), scripts(right)
	if len(a) != len(b) {
		return false
	}
	for id, code := range a {
		if b[id] != code {
			return false
		}
	}
	return true
}
