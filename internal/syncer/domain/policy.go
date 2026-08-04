package domain

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

// WorkloadIdentity 是授權判斷所需的最小 Kubernetes workload 身分。
type WorkloadIdentity struct {
	Namespace      string
	ServiceAccount string
}

// Decision 是不包含敏感路徑的授權結果。
type Decision struct {
	Allowed bool
	RuleID  string
	Reason  string
}

// Policy 包含 Webhook 與背景同步各自的規則。
type Policy struct {
	Version      string       `yaml:"version"`
	WebhookRules []PolicyRule `yaml:"webhook_rules"`
	SyncRules    []PolicyRule `yaml:"sync_rules"`
	sourceFile   string
}

// PolicyRule 將 workload subject 對應至可使用的機密資源。
type PolicyRule struct {
	ID              string         `yaml:"id"`
	Namespaces      []string       `yaml:"namespaces"`
	NamespaceGlobs  []string       `yaml:"namespace_globs"`
	ServiceAccounts []string       `yaml:"service_accounts"`
	Resources       []ResourceRule `yaml:"resources"`
	sourceFile      string
}

// ResourceRule 定義 backend、path 與 key 的允許範圍。
type ResourceRule struct {
	Backend             string   `yaml:"backend"`
	PathPrefixes        []string `yaml:"path_prefixes"`
	PathPrefixTemplates []string `yaml:"path_prefix_templates"`
	Keys                []string `yaml:"keys"`
}

// SecretAuthorizer 定義 Webhook 與 Sync 的授權契約。
type SecretAuthorizer interface {
	AuthorizeWebhook(identity WorkloadIdentity, ref SecretRef) Decision
	AuthorizeSync(namespace string, ref SecretRef) Decision
}

// PolicyAuthorizer 使用啟動時驗證完成的 Policy 執行授權。
type PolicyAuthorizer struct{ policy *Policy }

// NewPolicyAuthorizer 建立 policy authorizer。
func NewPolicyAuthorizer(policy *Policy) *PolicyAuthorizer { return &PolicyAuthorizer{policy: policy} }

// LoadPolicy 從互斥的單檔或目錄來源載入並完整驗證 policy。
func LoadPolicy(policyFile, policyDir string) (*Policy, error) {
	if policyFile != "" && policyDir != "" {
		return nil, fmt.Errorf("policy_file and policy_dir are mutually exclusive")
	}
	if policyFile == "" && policyDir == "" {
		return nil, fmt.Errorf("policy source is not configured")
	}
	if policyFile != "" {
		p, err := decodePolicyFile(policyFile)
		if err != nil {
			return nil, fmt.Errorf("load %s: %w", filepath.Base(policyFile), err)
		}
		if err := p.Validate(); err != nil {
			return nil, err
		}
		return p, nil
	}
	return loadPolicyDir(policyDir)
}

func loadPolicyDir(dir string) (*Policy, error) {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve policy directory: %w", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, fmt.Errorf("read policy directory: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if ext == ".yaml" || ext == ".yml" {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return nil, fmt.Errorf("policy directory contains no YAML files")
	}

	merged := &Policy{}
	for _, name := range names {
		candidate, err := filepath.EvalSymlinks(filepath.Join(root, name))
		if err != nil {
			return nil, fmt.Errorf("resolve policy file %s: %w", name, err)
		}
		rel, err := filepath.Rel(root, candidate)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("policy file %s points outside policy directory", name)
		}
		p, err := decodePolicyFile(candidate)
		if err != nil {
			return nil, fmt.Errorf("load %s: %w", name, err)
		}
		if merged.Version == "" {
			merged.Version = p.Version
			merged.sourceFile = p.sourceFile
		} else if merged.Version != p.Version {
			return nil, fmt.Errorf("policy version mismatch: %s", name)
		}
		merged.WebhookRules = append(merged.WebhookRules, p.WebhookRules...)
		merged.SyncRules = append(merged.SyncRules, p.SyncRules...)
	}
	if err := merged.Validate(); err != nil {
		return nil, err
	}
	return merged, nil
}

func decodePolicyFile(path string) (policy *Policy, retErr error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open policy: %w", err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("close policy: %w", err))
		}
	}()
	decoder := yaml.NewDecoder(f)
	decoder.KnownFields(true)
	var p Policy
	if err := decoder.Decode(&p); err != nil {
		return nil, fmt.Errorf("decode policy: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("policy must contain exactly one YAML document")
	}
	p.sourceFile = filepath.Base(path)
	for i := range p.WebhookRules {
		p.WebhookRules[i].sourceFile = p.sourceFile
	}
	for i := range p.SyncRules {
		p.SyncRules[i].sourceFile = p.sourceFile
	}
	return &p, nil
}

// Validate 驗證 policy schema 與所有規則的安全邊界。
func (p *Policy) Validate() error {
	if p == nil || p.Version != "v1" {
		if p != nil && p.sourceFile != "" {
			return fmt.Errorf("%s: policy version must be v1", p.sourceFile)
		}
		return fmt.Errorf("policy version must be v1")
	}
	seen := make(map[string]string)
	groups := []struct {
		name  string
		rules []PolicyRule
	}{
		{name: "webhook_rules", rules: p.WebhookRules},
		{name: "sync_rules", rules: p.SyncRules},
	}
	for _, group := range groups {
		for index, rule := range group.rules {
			location := policyRuleLocation(rule, group.name, index)
			if rule.ID == "" {
				return fmt.Errorf("%s: policy rule ID must not be empty", location)
			}
			if firstLocation, ok := seen[rule.ID]; ok {
				return fmt.Errorf("%s: duplicate policy rule ID %q; first defined at %s", location, rule.ID, firstLocation)
			}
			seen[rule.ID] = location
			if len(rule.Namespaces)+len(rule.NamespaceGlobs) == 0 {
				return fmt.Errorf("%s (rule %q) must define a namespace", location, rule.ID)
			}
			for _, glob := range rule.NamespaceGlobs {
				if glob == "" || strings.ContainsAny(glob, `/\\[]`) {
					return fmt.Errorf("%s (rule %q) has an invalid namespace glob", location, rule.ID)
				}
			}
			if len(rule.Resources) == 0 {
				return fmt.Errorf("%s (rule %q) must define resources", location, rule.ID)
			}
			for _, resource := range rule.Resources {
				if resource.Backend != "vault" && resource.Backend != "aws" {
					return fmt.Errorf("%s (rule %q) has an invalid backend", location, rule.ID)
				}
				if len(resource.PathPrefixes)+len(resource.PathPrefixTemplates) == 0 {
					return fmt.Errorf("%s (rule %q) must define a path rule", location, rule.ID)
				}
				for _, tmpl := range resource.PathPrefixTemplates {
					if strings.ReplaceAll(tmpl, "{{namespace}}", "") == tmpl || strings.Contains(strings.ReplaceAll(tmpl, "{{namespace}}", ""), "{{") {
						return fmt.Errorf("%s (rule %q) has an invalid path template", location, rule.ID)
					}
				}
			}
		}
	}
	return nil
}

func policyRuleLocation(rule PolicyRule, group string, index int) string {
	location := fmt.Sprintf("%s[%d]", group, index)
	if rule.sourceFile == "" {
		return location
	}
	return rule.sourceFile + " " + location
}

// AuthorizeWebhook 依 namespace、ServiceAccount 與 resource rule 判斷 Webhook 存取。
func (a *PolicyAuthorizer) AuthorizeWebhook(identity WorkloadIdentity, ref SecretRef) Decision {
	return authorize(a.policy.WebhookRules, identity.Namespace, identity.ServiceAccount, ref, true)
}

// AuthorizeSync 依 Secret namespace 與 resource rule 判斷背景同步存取。
func (a *PolicyAuthorizer) AuthorizeSync(namespace string, ref SecretRef) Decision {
	return authorize(a.policy.SyncRules, namespace, "", ref, false)
}

func authorize(rules []PolicyRule, namespace, serviceAccount string, ref SecretRef, checkSA bool) Decision {
	for _, rule := range rules {
		if !matchesNamespace(rule, namespace) || (checkSA && !contains(rule.ServiceAccounts, serviceAccount)) {
			continue
		}
		for _, resource := range rule.Resources {
			if resource.Backend != ref.Backend || !keysAllowed(resource.Keys, ref.Keys) {
				continue
			}
			prefixes := append([]string{}, resource.PathPrefixes...)
			for _, tmpl := range resource.PathPrefixTemplates {
				prefixes = append(prefixes, strings.ReplaceAll(tmpl, "{{namespace}}", namespace))
			}
			for _, prefix := range prefixes {
				if pathAllowed(ref.Backend, prefix, ref.Path) {
					return Decision{Allowed: true, RuleID: rule.ID, Reason: "allowed"}
				}
			}
		}
	}
	return Decision{Reason: "no_matching_rule"}
}

func matchesNamespace(rule PolicyRule, namespace string) bool {
	if contains(rule.Namespaces, namespace) {
		return true
	}
	for _, glob := range rule.NamespaceGlobs {
		if ok, _ := filepath.Match(glob, namespace); ok {
			return true
		}
	}
	return false
}

func keysAllowed(allowed, requested []string) bool {
	if len(allowed) == 0 {
		return true
	}
	if len(requested) == 0 {
		return false
	}
	for _, key := range requested {
		if !contains(allowed, key) {
			return false
		}
	}
	return true
}

func pathAllowed(backend, prefix, requested string) bool {
	if backend == "vault" {
		base, ok1 := normalizeVaultPath(prefix)
		path, ok2 := normalizeVaultPath(requested)
		return ok1 && ok2 && (path == base || strings.HasPrefix(path, base+"/"))
	}
	base := strings.TrimSuffix(strings.TrimSpace(prefix), "/")
	path := strings.TrimSpace(requested)
	if base == "" || path == "" || hasControl(base) || hasControl(path) {
		return false
	}
	return path == base || strings.HasPrefix(path, base+"/")
}

func normalizeVaultPath(value string) (string, bool) {
	value = strings.TrimSuffix(strings.TrimSpace(value), "/")
	if value == "" || strings.HasPrefix(value, "/") || hasControl(value) {
		return "", false
	}
	for _, part := range strings.Split(value, "/") {
		if part == "" || part == "." || part == ".." {
			return "", false
		}
	}
	return value, true
}

func hasControl(value string) bool {
	for _, r := range value {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func contains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
