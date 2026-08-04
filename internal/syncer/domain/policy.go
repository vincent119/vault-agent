package domain

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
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

// PolicySnapshot 保存經完整驗證的 immutable policy 與內部內容識別。
type PolicySnapshot struct {
	policy      *Policy
	fingerprint [sha256.Size]byte
}

// SameContent 判斷兩個 snapshot 的來源內容是否相同。
func (s *PolicySnapshot) SameContent(other *PolicySnapshot) bool {
	return s != nil && other != nil && s.fingerprint == other.fingerprint
}

type policyGeneration struct {
	policy      *Policy
	fingerprint [sha256.Size]byte
	number      uint64
}

// ReloadablePolicyAuthorizer 以 atomic generation 提供並行安全的 policy 切換。
type ReloadablePolicyAuthorizer struct {
	current atomic.Pointer[policyGeneration]
}

// NewReloadablePolicyAuthorizer 以初始有效 snapshot 建立 generation 1。
func NewReloadablePolicyAuthorizer(snapshot *PolicySnapshot) *ReloadablePolicyAuthorizer {
	authorizer := &ReloadablePolicyAuthorizer{}
	if snapshot != nil && snapshot.policy != nil {
		authorizer.current.Store(&policyGeneration{
			policy:      snapshot.policy,
			fingerprint: snapshot.fingerprint,
			number:      1,
		})
	}
	return authorizer
}

// Publish 在內容改變時原子發布下一個 generation。
func (a *ReloadablePolicyAuthorizer) Publish(snapshot *PolicySnapshot) (uint64, bool) {
	if a == nil || snapshot == nil || snapshot.policy == nil {
		return 0, false
	}
	for {
		current := a.current.Load()
		if current != nil && current.fingerprint == snapshot.fingerprint {
			return current.number, false
		}
		number := uint64(1)
		if current != nil {
			number = current.number + 1
		}
		next := &policyGeneration{policy: snapshot.policy, fingerprint: snapshot.fingerprint, number: number}
		if a.current.CompareAndSwap(current, next) {
			return number, true
		}
	}
}

// Generation 回傳目前程序內 policy generation。
func (a *ReloadablePolicyAuthorizer) Generation() uint64 {
	if a == nil {
		return 0
	}
	current := a.current.Load()
	if current == nil {
		return 0
	}
	return current.number
}

// NewPolicyAuthorizer 建立 policy authorizer。
func NewPolicyAuthorizer(policy *Policy) *PolicyAuthorizer { return &PolicyAuthorizer{policy: policy} }

// LoadPolicy 從互斥的單檔或目錄來源載入並完整驗證 policy。
func LoadPolicy(policyFile, policyDir string) (*Policy, error) {
	snapshot, err := LoadPolicySnapshot(policyFile, policyDir)
	if err != nil {
		return nil, err
	}
	return snapshot.policy, nil
}

// ErrPolicySourceChanged 表示載入驗證期間 policy source 已切換世代。
var ErrPolicySourceChanged = errors.New("policy source changed during load")

type policySourceFile struct {
	name string
	data []byte
}

type policySourceReader func(string, string) ([]policySourceFile, [sha256.Size]byte, error)

// LoadPolicySnapshot 從穩定來源建立經完整驗證的 policy snapshot。
func LoadPolicySnapshot(policyFile, policyDir string) (*PolicySnapshot, error) {
	return loadPolicySnapshot(policyFile, policyDir, readPolicySource)
}

func loadPolicySnapshot(policyFile, policyDir string, readSource policySourceReader) (*PolicySnapshot, error) {
	files, fingerprint, err := readSource(policyFile, policyDir)
	if err != nil {
		return nil, err
	}
	policy, err := decodePolicySource(files)
	if err != nil {
		return nil, err
	}
	_, currentFingerprint, err := readSource(policyFile, policyDir)
	if err != nil {
		return nil, err
	}
	if fingerprint != currentFingerprint {
		return nil, ErrPolicySourceChanged
	}
	return &PolicySnapshot{policy: policy, fingerprint: fingerprint}, nil
}

func readPolicySource(policyFile, policyDir string) ([]policySourceFile, [sha256.Size]byte, error) {
	if policyFile != "" && policyDir != "" {
		return nil, [sha256.Size]byte{}, fmt.Errorf("policy_file and policy_dir are mutually exclusive")
	}
	if policyFile == "" && policyDir == "" {
		return nil, [sha256.Size]byte{}, fmt.Errorf("policy source is not configured")
	}
	if policyFile != "" {
		data, err := os.ReadFile(policyFile)
		if err != nil {
			return nil, [sha256.Size]byte{}, fmt.Errorf("load %s: open policy: %w", filepath.Base(policyFile), err)
		}
		files := []policySourceFile{{name: filepath.Base(policyFile), data: data}}
		return files, fingerprintPolicySource(files, false), nil
	}
	return readPolicyDir(policyDir)
}

func readPolicyDir(dir string) ([]policySourceFile, [sha256.Size]byte, error) {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, [sha256.Size]byte{}, fmt.Errorf("resolve policy directory: %w", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, [sha256.Size]byte{}, fmt.Errorf("read policy directory: %w", err)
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
		return nil, [sha256.Size]byte{}, fmt.Errorf("policy directory contains no YAML files")
	}

	files := make([]policySourceFile, 0, len(names))
	for _, name := range names {
		candidate, err := filepath.EvalSymlinks(filepath.Join(root, name))
		if err != nil {
			return nil, [sha256.Size]byte{}, fmt.Errorf("resolve policy file %s: %w", name, err)
		}
		rel, err := filepath.Rel(root, candidate)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, [sha256.Size]byte{}, fmt.Errorf("policy file %s points outside policy directory", name)
		}
		data, err := os.ReadFile(candidate)
		if err != nil {
			return nil, [sha256.Size]byte{}, fmt.Errorf("load %s: open policy: %w", name, err)
		}
		files = append(files, policySourceFile{name: name, data: data})
	}
	return files, fingerprintPolicySource(files, true), nil
}

func fingerprintPolicySource(files []policySourceFile, includeNames bool) [sha256.Size]byte {
	hash := sha256.New()
	var size [8]byte
	for _, file := range files {
		if includeNames {
			binary.BigEndian.PutUint64(size[:], uint64(len(file.name)))
			_, _ = hash.Write(size[:])
			_, _ = hash.Write([]byte(file.name))
		}
		binary.BigEndian.PutUint64(size[:], uint64(len(file.data)))
		_, _ = hash.Write(size[:])
		_, _ = hash.Write(file.data)
	}
	var fingerprint [sha256.Size]byte
	copy(fingerprint[:], hash.Sum(nil))
	return fingerprint
}

func decodePolicySource(files []policySourceFile) (*Policy, error) {
	merged := &Policy{}
	for _, file := range files {
		policy, err := decodePolicyBytes(file.name, file.data)
		if err != nil {
			return nil, fmt.Errorf("load %s: %w", file.name, err)
		}
		if merged.Version == "" {
			merged.Version = policy.Version
			merged.sourceFile = policy.sourceFile
		} else if merged.Version != policy.Version {
			return nil, fmt.Errorf("policy version mismatch: %s", file.name)
		}
		merged.WebhookRules = append(merged.WebhookRules, policy.WebhookRules...)
		merged.SyncRules = append(merged.SyncRules, policy.SyncRules...)
	}
	if err := merged.Validate(); err != nil {
		return nil, err
	}
	return merged, nil
}

func decodePolicyBytes(name string, data []byte) (*Policy, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var p Policy
	if err := decoder.Decode(&p); err != nil {
		return nil, fmt.Errorf("decode policy: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("policy must contain exactly one YAML document")
	}
	p.sourceFile = filepath.Base(name)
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

// AuthorizeWebhook 使用方法開始時取得的單一 generation 執行判斷。
func (a *ReloadablePolicyAuthorizer) AuthorizeWebhook(identity WorkloadIdentity, ref SecretRef) Decision {
	if a == nil {
		return Decision{Reason: "policy authorizer is not initialized"}
	}
	current := a.current.Load()
	if current == nil || current.policy == nil {
		return Decision{Reason: "policy authorizer is not initialized"}
	}
	return authorize(current.policy.WebhookRules, identity.Namespace, identity.ServiceAccount, ref, true)
}

// AuthorizeSync 使用方法開始時取得的單一 generation 執行判斷。
func (a *ReloadablePolicyAuthorizer) AuthorizeSync(namespace string, ref SecretRef) Decision {
	if a == nil {
		return Decision{Reason: "policy authorizer is not initialized"}
	}
	current := a.current.Load()
	if current == nil || current.policy == nil {
		return Decision{Reason: "policy authorizer is not initialized"}
	}
	return authorize(current.policy.SyncRules, namespace, "", ref, false)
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
