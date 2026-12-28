package sub2

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const DefaultOpenAIBaseURL = "https://api.openai.com"

var (
	ErrProxyUnavailable = errors.New("configured proxy is missing, deleted, or inactive; refusing direct fallback")
	ErrEmptyUpstreamURL = errors.New("upstream account has no base_url configured")
)

type GroupMeta struct {
	ID                 int64
	Name               string
	Platform           string
	Status             string
	DefaultMappedModel string
}

type AccountMeta struct {
	AccountID        int64
	GroupID          int64
	Name             string
	Platform         string
	AccountType      string
	Status           string
	Schedulable      bool
	Priority         int
	BaseURLDisplay   string
	ProxyLabel       string
	ModelMappingHint string
}

// LiveCredential holds in-memory-only credentials fetched right before a probe.
// NEVER serialize to disk or database.
type LiveCredential struct {
	AccountID               int64
	AccountName             string
	AccountType             string
	Platform                string
	Status                  string
	Schedulable             bool
	ExpiresAt               *time.Time
	RateLimitResetAt        *time.Time
	OverloadUntil           *time.Time
	TempUnschedulableUntil  *time.Time
	BaseURL                 string
	APIKey                  string
	ProxyURL                string
	ModelMapping            map[string]string
	DefaultMapping          string
}

// CooldownReason returns a non-empty reason if the account is currently expired, rate-limited,
// overloaded, or temporarily unschedulable in sub2api.
func (c *LiveCredential) CooldownReason(now time.Time) string {
	if c.ExpiresAt != nil && !c.ExpiresAt.After(now) {
		return "sub2api 账号已过期"
	}
	if c.RateLimitResetAt != nil && c.RateLimitResetAt.After(now) {
		return "sub2api 账号正处于 429 限流冷却期"
	}
	if c.OverloadUntil != nil && c.OverloadUntil.After(now) {
		return "sub2api 账号正处于过载保护期"
	}
	if c.TempUnschedulableUntil != nil && c.TempUnschedulableUntil.After(now) {
		return "sub2api 账号正处于临时停调度窗口"
	}
	return ""
}

type Reader interface {
	ListOpenAIGroupsAndAccounts(ctx context.Context, dsn string) ([]GroupMeta, []AccountMeta, error)
	FetchLiveCredential(ctx context.Context, dsn string, groupID, accountID int64) (*LiveCredential, error)
	Ping(ctx context.Context, dsn string) error
	EvictDSN(dsn string)
	Close()
}

type PGReader struct {
	mu    sync.Mutex
	pools map[string]*pgxpool.Pool
}

func NewPGReader() *PGReader {
	return &PGReader{
		pools: make(map[string]*pgxpool.Pool),
	}
}

func (r *PGReader) EvictDSN(dsn string) {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return
	}
	r.mu.Lock()
	if p, ok := r.pools[dsn]; ok {
		delete(r.pools, dsn)
		r.mu.Unlock()
		p.Close()
		return
	}
	r.mu.Unlock()
}

func (r *PGReader) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, p := range r.pools {
		p.Close()
		delete(r.pools, k)
	}
}

func (r *PGReader) getPool(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return nil, errors.New("sub2api readonly postgres DSN is empty")
	}

	r.mu.Lock()
	if existing, ok := r.pools[dsn]; ok {
		r.mu.Unlock()
		return existing, nil
	}
	r.mu.Unlock()

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse sub2api postgres dsn: %w", err)
	}
	cfg.MaxConns = 3
	cfg.MinConns = 0
	cfg.MaxConnLifetime = 10 * time.Minute
	cfg.MaxConnIdleTime = 2 * time.Minute
	cfg.HealthCheckPeriod = 1 * time.Minute
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = "5000"
	cfg.ConnConfig.RuntimeParams["application_name"] = "sub2-hub-readonly"

	dialCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	pool, err := pgxpool.NewWithConfig(dialCtx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect sub2api postgres: %w", err)
	}

	r.mu.Lock()
	if existing, ok := r.pools[dsn]; ok {
		r.mu.Unlock()
		pool.Close()
		return existing, nil
	}
	// Cap total cached pools to avoid leaks across DSN rotations; close evicted pool OUTSIDE the lock.
	var evicted *pgxpool.Pool
	if len(r.pools) >= 8 {
		for k, old := range r.pools {
			delete(r.pools, k)
			evicted = old
			break
		}
	}
	r.pools[dsn] = pool
	r.mu.Unlock()
	if evicted != nil {
		evicted.Close()
	}
	return pool, nil
}

func (r *PGReader) Ping(ctx context.Context, dsn string) error {
	pool, err := r.getPool(ctx, dsn)
	if err != nil {
		return err
	}
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return pool.Ping(pingCtx)
}

// ListOpenAIGroupsAndAccounts syncs ONLY non-secret metadata.
// Notice SQL projects ONLY credentials->>'base_url' and credentials->'model_mapping',
// NEVER transferring api_key or OAuth tokens during metadata sync.
func (r *PGReader) ListOpenAIGroupsAndAccounts(ctx context.Context, dsn string) ([]GroupMeta, []AccountMeta, error) {
	pool, err := r.getPool(ctx, dsn)
	if err != nil {
		return nil, nil, err
	}

	qCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	tx, err := pool.BeginTx(qCtx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, nil, fmt.Errorf("begin readonly tx: %w", err)
	}
	defer func() { _ = tx.Rollback(qCtx) }()

	groupRows, err := tx.Query(qCtx, `
		SELECT id, name, platform, status, COALESCE(default_mapped_model, '')
		FROM groups
		WHERE deleted_at IS NULL
		  AND LOWER(platform) = 'openai'
		ORDER BY sort_order ASC, id ASC
	`)
	if err != nil {
		return nil, nil, fmt.Errorf("query sub2api groups: %w", err)
	}
	defer groupRows.Close()

	var groups []GroupMeta
	groupIDs := make([]int64, 0)
	for groupRows.Next() {
		var g GroupMeta
		if err := groupRows.Scan(&g.ID, &g.Name, &g.Platform, &g.Status, &g.DefaultMappedModel); err != nil {
			return nil, nil, fmt.Errorf("scan group: %w", err)
		}
		groups = append(groups, g)
		groupIDs = append(groupIDs, g.ID)
	}
	if err := groupRows.Err(); err != nil {
		return nil, nil, err
	}
	if len(groupIDs) == 0 {
		return groups, nil, nil
	}

	accRows, err := tx.Query(qCtx, `
		SELECT
			a.id,
			ag.group_id,
			a.name,
			a.platform,
			a.type,
			a.status,
			a.schedulable,
			ag.priority,
			COALESCE(a.credentials->>'base_url', ''),
			COALESCE(a.credentials->'model_mapping', '{}'::jsonb),
			COALESCE(p.name, '')
		FROM account_groups ag
		INNER JOIN accounts a ON a.id = ag.account_id
		LEFT JOIN proxies p ON p.id = a.proxy_id AND p.deleted_at IS NULL
		WHERE ag.group_id = ANY($1)
		  AND a.deleted_at IS NULL
		  AND LOWER(a.platform) = 'openai'
		ORDER BY ag.group_id ASC, ag.priority ASC, a.id ASC
	`, groupIDs)
	if err != nil {
		return nil, nil, fmt.Errorf("query sub2api group accounts: %w", err)
	}
	defer accRows.Close()

	var accounts []AccountMeta
	for accRows.Next() {
		var (
			meta         AccountMeta
			rawBaseURL   string
			mappingBytes []byte
			proxyName    string
		)
		if err := accRows.Scan(
			&meta.AccountID,
			&meta.GroupID,
			&meta.Name,
			&meta.Platform,
			&meta.AccountType,
			&meta.Status,
			&meta.Schedulable,
			&meta.Priority,
			&rawBaseURL,
			&mappingBytes,
			&proxyName,
		); err != nil {
			return nil, nil, fmt.Errorf("scan account: %w", err)
		}

		mapping := parseModelMappingJSON(mappingBytes)
		meta.BaseURLDisplay = SanitizeBaseURLDisplay(rawBaseURL, meta.AccountType)
		if strings.TrimSpace(proxyName) == "" {
			meta.ProxyLabel = "直连"
		} else {
			meta.ProxyLabel = proxyName
		}
		meta.ModelMappingHint = SummarizeModelMapping(mapping)
		accounts = append(accounts, meta)
	}
	if err := accRows.Err(); err != nil {
		return nil, nil, err
	}

	return groups, accounts, nil
}

func (r *PGReader) FetchLiveCredential(ctx context.Context, dsn string, groupID, accountID int64) (*LiveCredential, error) {
	pool, err := r.getPool(ctx, dsn)
	if err != nil {
		return nil, err
	}

	qCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	tx, err := pool.BeginTx(qCtx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin readonly tx: %w", err)
	}
	defer func() { _ = tx.Rollback(qCtx) }()

	var (
		cred                                   LiveCredential
		rawBaseURL, apiKey                     string
		mappingBytes                           []byte
		proxyID                                *int64
		proxyProto, proxyHost, proxyUser, pass string
		proxyPort                              int
		proxyStatus                            string
	)
	// P1-15: Project ONLY the minimal fields required for probing (base_url, api_key, model_mapping),
	// never transferring unrelated OAuth tokens or extra credentials JSON blobs over the wire.
	err = tx.QueryRow(qCtx, `
		SELECT
			a.id,
			a.name,
			a.type,
			a.platform,
			a.status,
			a.schedulable,
			a.expires_at,
			a.rate_limit_reset_at,
			a.overload_until,
			a.temp_unschedulable_until,
			COALESCE(a.credentials->>'base_url', ''),
			COALESCE(a.credentials->>'api_key', ''),
			COALESCE(a.credentials->'model_mapping', '{}'::jsonb),
			COALESCE(g.default_mapped_model, ''),
			a.proxy_id,
			COALESCE(p.protocol, ''),
			COALESCE(p.host, ''),
			COALESCE(p.port, 0),
			COALESCE(p.username, ''),
			COALESCE(p.password, ''),
			COALESCE(p.status, '')
		FROM accounts a
		INNER JOIN account_groups ag ON ag.account_id = a.id AND ag.group_id = $1
		INNER JOIN groups g ON g.id = ag.group_id AND g.deleted_at IS NULL
		LEFT JOIN proxies p ON p.id = a.proxy_id AND p.deleted_at IS NULL
		WHERE a.id = $2
		  AND a.deleted_at IS NULL
		LIMIT 1
	`, groupID, accountID).Scan(
		&cred.AccountID,
		&cred.AccountName,
		&cred.AccountType,
		&cred.Platform,
		&cred.Status,
		&cred.Schedulable,
		&cred.ExpiresAt,
		&cred.RateLimitResetAt,
		&cred.OverloadUntil,
		&cred.TempUnschedulableUntil,
		&rawBaseURL,
		&apiKey,
		&mappingBytes,
		&cred.DefaultMapping,
		&proxyID,
		&proxyProto,
		&proxyHost,
		&proxyPort,
		&proxyUser,
		&pass,
		&proxyStatus,
	)
	if err != nil {
		return nil, fmt.Errorf("query live account credential (group=%d, account=%d): %w", groupID, accountID, err)
	}

	rawBaseURL = strings.TrimRight(strings.TrimSpace(rawBaseURL), "/")
	apiKey = strings.TrimSpace(apiKey)
	mapping := parseModelMappingJSON(mappingBytes)
	// Only default to api.openai.com for openai direct apikey accounts; upstream accounts must declare base_url.
	if rawBaseURL == "" {
		if strings.EqualFold(cred.Platform, "openai") && IsDirectAPIKeyType(cred.AccountType) {
			rawBaseURL = DefaultOpenAIBaseURL
		} else {
			return nil, ErrEmptyUpstreamURL
		}
	}
	cred.BaseURL = rawBaseURL
	cred.APIKey = apiKey
	cred.ModelMapping = mapping

	// If account explicitly references a proxy_id, NEVER silently fall back to direct egress if proxy is unavailable.
	if proxyID != nil && *proxyID > 0 {
		if proxyHost == "" || proxyPort <= 0 || (proxyStatus != "" && !strings.EqualFold(proxyStatus, "active")) {
			return nil, ErrProxyUnavailable
		}
		cred.ProxyURL = buildProxyURL(proxyProto, proxyHost, proxyPort, proxyUser, pass)
	}
	return &cred, nil
}

// ResolveMappedModel applies deterministic precedence: exact -> longest prefix wildcard -> "*" -> group default -> passthrough.
func ResolveMappedModel(requested string, mapping map[string]string, groupDefault string) string {
	req := strings.TrimSpace(requested)
	if req == "" {
		return req
	}
	if len(mapping) > 0 {
		if mapped, ok := mapping[req]; ok && strings.TrimSpace(mapped) != "" {
			return strings.TrimSpace(mapped)
		}
		prefixes := make([]string, 0)
		for pattern := range mapping {
			if strings.HasSuffix(pattern, "*") && pattern != "*" {
				prefixes = append(prefixes, pattern)
			}
		}
		// Longest prefix first, lexicographical tie-break for 100% deterministic selection.
		sort.Slice(prefixes, func(i, j int) bool {
			if len(prefixes[i]) != len(prefixes[j]) {
				return len(prefixes[i]) > len(prefixes[j])
			}
			return prefixes[i] < prefixes[j]
		})
		for _, pattern := range prefixes {
			prefix := strings.TrimSuffix(pattern, "*")
			target := strings.TrimSpace(mapping[pattern])
			if strings.HasPrefix(req, prefix) && target != "" {
				if strings.HasSuffix(target, "*") {
					return strings.TrimSuffix(target, "*") + strings.TrimPrefix(req, prefix)
				}
				return target
			}
		}
		if mapped, ok := mapping["*"]; ok && strings.TrimSpace(mapped) != "" {
			return strings.TrimSpace(mapped)
		}
	}
	if strings.TrimSpace(groupDefault) != "" {
		return strings.TrimSpace(groupDefault)
	}
	return req
}

// IsDirectAPIKeyType returns true for account types with direct API key credentials.
func IsDirectAPIKeyType(accountType string) bool {
	t := strings.ToLower(strings.TrimSpace(accountType))
	return t == "apikey" || t == "api_key"
}

func parseCredentialsJSON(raw []byte) (baseURL string, apiKey string, mapping map[string]string) {
	mapping = map[string]string{}
	if len(raw) == 0 {
		return "", "", mapping
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return "", "", mapping
	}
	if v, ok := obj["base_url"].(string); ok {
		baseURL = strings.TrimRight(strings.TrimSpace(v), "/")
	}
	if v, ok := obj["api_key"].(string); ok {
		apiKey = strings.TrimSpace(v)
	}
	if mm, ok := obj["model_mapping"].(map[string]any); ok {
		for k, val := range mm {
			if s, ok := val.(string); ok && strings.TrimSpace(s) != "" {
				mapping[k] = strings.TrimSpace(s)
			}
		}
	}
	return baseURL, apiKey, mapping
}

func parseModelMappingJSON(raw []byte) map[string]string {
	mapping := map[string]string{}
	if len(raw) == 0 {
		return mapping
	}
	var mm map[string]any
	if err := json.Unmarshal(raw, &mm); err != nil {
		return mapping
	}
	for k, val := range mm {
		if s, ok := val.(string); ok && strings.TrimSpace(s) != "" {
			mapping[k] = strings.TrimSpace(s)
		}
	}
	return mapping
}

// SanitizeBaseURLDisplay returns ONLY scheme://host; never leaks paths, query params, or unparseable raw strings.
func SanitizeBaseURLDisplay(rawURL, accountType string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		if IsDirectAPIKeyType(accountType) {
			return DefaultOpenAIBaseURL
		}
		return "oauth://openai"
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "invalid://masked"
	}
	return fmt.Sprintf("%s://%s", strings.ToLower(u.Scheme), u.Host)
}

func SummarizeModelMapping(mapping map[string]string) string {
	if len(mapping) == 0 {
		return ""
	}
	keys := make([]string, 0, len(mapping))
	for k := range mapping {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, 2)
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s → %s", k, mapping[k]))
		if len(parts) >= 2 {
			break
		}
	}
	if len(keys) > 2 {
		parts = append(parts, fmt.Sprintf("+%d项", len(keys)-2))
	}
	return strings.Join(parts, ", ")
}

func buildProxyURL(proto, host string, port int, user, pass string) string {
	proto = strings.ToLower(strings.TrimSpace(proto))
	if proto == "" {
		proto = "http"
	}
	u := &url.URL{
		Scheme: proto,
		Host:   fmt.Sprintf("%s:%d", host, port),
	}
	if user != "" {
		if pass != "" {
			u.User = url.UserPassword(user, pass)
		} else {
			u.User = url.User(user)
		}
	}
	return u.String()
}
