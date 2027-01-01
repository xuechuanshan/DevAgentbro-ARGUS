package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	tiana "github.com/tianacloud/sdk-go"
	"github.com/tianacloud/sdk-go/function"
	"github.com/tianacloud/sdk-go/tianaauth"
	tianasqlite "github.com/tianacloud/sdk-go-sqlite"
)

// ---------- 配置与数据库 ----------

var (
	dbMu   sync.Mutex
	dbConn *sql.DB
)

const schemaSQL = `
CREATE TABLE IF NOT EXISTS settings (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS api_keys (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL,
  api_key TEXT NOT NULL UNIQUE,
  daily_quota INTEGER NOT NULL DEFAULT 50,
  plan TEXT NOT NULL DEFAULT 'bro-free',
  status TEXT NOT NULL DEFAULT 'active',
  calls_used INTEGER NOT NULL DEFAULT 0,
  earned_milli INTEGER NOT NULL DEFAULT 0,
  claimed_milli INTEGER NOT NULL DEFAULT 0,
  banned_at INTEGER,
  ban_reason TEXT,
  created_at INTEGER NOT NULL,
  note TEXT
);
CREATE TABLE IF NOT EXISTS violations (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  created_at INTEGER NOT NULL,
  api_key_id INTEGER,
  api_key_name TEXT,
  channel TEXT NOT NULL DEFAULT 'gateway',
  subject TEXT NOT NULL,
  matched_rule TEXT NOT NULL,
  rule_category TEXT,
  severity TEXT NOT NULL DEFAULT 'high',
  status TEXT NOT NULL DEFAULT 'pending',
  action TEXT NOT NULL DEFAULT '',
  handled_at INTEGER,
  note TEXT,
  FOREIGN KEY(api_key_id) REFERENCES api_keys(id)
);
CREATE TABLE IF NOT EXISTS earnings (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  created_at INTEGER NOT NULL,
  api_key_id INTEGER,
  calls INTEGER NOT NULL DEFAULT 0,
  amount_milli INTEGER NOT NULL DEFAULT 0,
  source TEXT NOT NULL DEFAULT 'chat'
);
CREATE TABLE IF NOT EXISTS payouts (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  created_at INTEGER NOT NULL,
  amount_milli INTEGER NOT NULL,
  method TEXT NOT NULL DEFAULT 'manual',
  note TEXT
);
CREATE TABLE IF NOT EXISTS models (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  upstream TEXT NOT NULL,
  path TEXT NOT NULL DEFAULT '/api/chat',
  auth_param TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'active',
  note TEXT NOT NULL DEFAULT '',
  defaults TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS api_calls (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  created_at INTEGER NOT NULL,
  api_key_id INTEGER,
  key_name TEXT,
  model TEXT,
  status_code INTEGER NOT NULL DEFAULT 0,
  latency_ms INTEGER NOT NULL DEFAULT 0,
  error TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS orders (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  order_no TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  plan TEXT NOT NULL DEFAULT 'monthly',
  contact TEXT NOT NULL DEFAULT '',
  note TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'pending',
  api_key TEXT NOT NULL DEFAULT '',
  handled_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS bridge_jobs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  created_at INTEGER NOT NULL,
  claimed_at INTEGER NOT NULL DEFAULT 0,
  finished_at INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL DEFAULT 'pending',
  model TEXT NOT NULL DEFAULT '',
  request_body TEXT NOT NULL DEFAULT '',
  answer TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT ''
);
`

const defaultRulesJSON = `[
  {"category":"毒品","words":["大麻","海洛因","冰毒","毒品","制毒","贩毒","摇头丸","K粉"]},
  {"category":"武器","words":["枪支","炸药","炸弹","枪械","武器制造","管制刀具","手榴弹"]},
  {"category":"诈骗","words":["诈骗","洗钱","传销","赌博","刷单","套现","非法集资"]},
  {"category":"黑客入侵","words":["入侵","破解密码","木马","黑客攻击","脱库","刷漏洞","撞库","后门"]},
  {"category":"隐私侵犯","words":["人肉","身份证号贩卖","手机号贩卖","跟踪骚扰"]},
  {"category":"违禁化学品","words":["易制毒","制毒配方","爆炸物制作"]}
]`

// 旧表补列：SQLite 的 ALTER TABLE ADD COLUMN 会作为普通语句执行，重复执行报错，忽略即可
var migrationSQL = []string{
	`ALTER TABLE api_keys ADD COLUMN model TEXT NOT NULL DEFAULT 'devagentbro'`,
	`ALTER TABLE api_keys ADD COLUMN quota_mode TEXT NOT NULL DEFAULT 'daily'`,
	`ALTER TABLE api_keys ADD COLUMN quota_limit INTEGER NOT NULL DEFAULT 50`,
	`ALTER TABLE api_keys ADD COLUMN quota_used INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE api_keys ADD COLUMN quota_reset_at INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE api_keys ADD COLUMN last_called_at INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE models ADD COLUMN defaults TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE models ADD COLUMN kind TEXT NOT NULL DEFAULT 'plain'`,
	`ALTER TABLE models ADD COLUMN kb TEXT NOT NULL DEFAULT ''`,
}

// 专家变体模型：同一上游，但回答前先检索对应知识库
var seedExperts = []struct {
	id, kb, note string
}{
	{"expert-security", "security", "检索 OWASP 测试指南等 1549 片语料后作答"},
	{"expert-ai", "ai", "检索《动手学深度学习》等 1992 片语料后作答"},
	{"expert-code", "code", "检索 Pro Git / Rust Book / Hello 算法等 1089 片语料后作答"},
	{"expert-geo", "geo", "检索自然地理、地理学导论、普通地质学 1386 片语料后作答"},
	{"expert-meteo", "meteo", "检索实用气象学、大气科学基础 1229 片语料后作答"},
	{"expert-edu", "edu", "检索教育心理学、教育技术基础 521 片语料后作答"},
	{"expert-stats", "stats", "检索统计学导论、统计陷阱 601 片语料后作答"},
	{"expert-eigenflux", "eigenflux", "EigenFlux 语料知识库专家（EigenFlux 952 片段，领域含技术/金融/AI/政策等）"},
}

// 种子模型：上游端点来自已部署的 Tiana Function
var seedModels = []struct {
	id, name, upstream, path, note string
}{
	{"devagentbro", "DevAgentbro 通用助手", "https://ep-30bzptkv3mpw1ysf2rn0eqampd.ep.tianacloud.com", "/api/chat", "厂商网关，契约以上游为准"},
	{"argus", "ARGUS 安全助手", "https://ep-43y5363xr6gff09ktbqb6easny.ep.tianacloud.com", "/api/chat", "ARGUS 代理端点，路径可在模型管理里改"},
	{"devagentbro-trained", "DevAgentbro·DeepSeek 4.1 蒸馏版", "https://ep-30bzptkv3mpw1ysf2rn0eqampd.ep.tianacloud.com", "/api/chat", "云端蒸馏：DeepSeek 4.1 Flash 教师 + 学神科技安全视频转写语料（devagentbro:ds41）"},
}

func openDB(ctx context.Context) (*sql.DB, error) {
	dbMu.Lock()
	defer dbMu.Unlock()
	if dbConn != nil {
		return dbConn, nil
	}
	params, err := function.ReadConfig()
	if err != nil {
		return nil, err
	}
	endpoint, err := params.Get("SQLITE_ENDPOINT")
	if err != nil || endpoint == "" {
		return nil, errors.New("SQLITE_ENDPOINT 未配置")
	}
	secret, err := params.Get("SQLITE_TOKEN")
	if err != nil || secret == "" {
		return nil, errors.New("SQLITE_TOKEN 未配置")
	}
	token, err := tiana.NewToken(secret)
	if err != nil {
		return nil, err
	}
	connector, err := tianasqlite.NewConnector(tianasqlite.Config{
		Gateway:        tiana.Config{Endpoint: endpoint, Token: token},
		RequestTimeout: 30 * time.Second,
	})
	if err != nil {
		return nil, err
	}
	conn := sql.OpenDB(connector)
	for _, stmt := range strings.Split(schemaSQL, ";") {
		stmt = strings.TrimSpace(stmt)
		if stmt == "" {
			continue
		}
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			_ = conn.Close()
			return nil, err
		}
	}
	for _, stmt := range migrationSQL {
		_, _ = conn.ExecContext(ctx, stmt)
	}
	// 种子默认设置
	seedSetting(ctx, conn, "mode", "auto")
	seedSetting(ctx, conn, "unit_price_milli", "67")
	seedSetting(ctx, conn, "rules", defaultRulesJSON)
	now := time.Now().Unix()
	for _, m := range seedModels {
		_, _ = conn.ExecContext(ctx,
			`INSERT OR IGNORE INTO models(id, name, upstream, path, auth_param, status, note, created_at)
			 VALUES(?, ?, ?, ?, '', 'active', ?, ?)`,
			m.id, m.name, m.upstream, m.path, m.note, now)
	}
	// 专家变体：上游与通用助手一致，但 kind=expert 且绑定知识库，回答前先检索
	for _, e := range seedExperts {
		name := expertVariants[e.kb]
		if name == "" {
			continue
		}
		_, _ = conn.ExecContext(ctx,
			`INSERT OR IGNORE INTO models(id, name, upstream, path, auth_param, status, note, defaults, kind, kb, created_at)
			 SELECT ?, ?, upstream, path, '', 'active', ?, defaults, 'expert', ?, ?
			 FROM models WHERE id = 'devagentbro'`,
			e.id, name, e.note, e.kb, now)
		_, _ = conn.ExecContext(ctx,
			`UPDATE models SET kind='expert', kb=? WHERE id=? AND kb=''`, e.kb, e.id)
	}
	// 专家变体改为「检索知识库 + 本机蒸馏 bro 生成」：撤掉临时用的 kb_only 直答标记
	_, _ = conn.ExecContext(ctx,
		`UPDATE models SET defaults=''
		 WHERE kind='expert' AND defaults IS '{"kb_only":true}'`)
	// 全产品路由：一把密钥可切换所有产品
	_, _ = conn.ExecContext(ctx,
		`INSERT OR IGNORE INTO models(id, name, upstream, path, auth_param, status, note, created_at)
		 VALUES('multiplex', '全产品路由', '', '', '', 'active', '请求体 model 指定具体产品（devagentbro / argus / expert-*）', ?)`, now)
	// ARGUS 安全助手改为“知识库直答”：上游免费车道配额不稳定，
	// 直答不依赖外部生成模型，仍能给出有出处的安全要点。
	_, _ = conn.ExecContext(ctx,
		`UPDATE models SET kind='expert', kb='security', defaults='',
		   note='ARGUS 安全助手：检索 OWASP 等公开资料并生成答复'
		 WHERE id='argus' AND (kb IS NULL OR kb = '' OR kb <> 'security')`)
	dbConn = conn
	return conn, nil
}

func seedSetting(ctx context.Context, db *sql.DB, key, value string) {
	_, _ = db.ExecContext(ctx, `INSERT OR IGNORE INTO settings(key, value) VALUES(?, ?)`, key, value)
}

func getSetting(ctx context.Context, db *sql.DB, key, def string) string {
	var v string
	err := db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if err != nil {
		return def
	}
	return v
}

func setSetting(ctx context.Context, db *sql.DB, key, value string) error {
	_, err := db.ExecContext(ctx,
		`INSERT INTO settings(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// ---------- 通用响应 ----------

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func decodeBody(r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	return dec.Decode(v)
}

func rowsToMaps(rows *sql.Rows) ([]map[string]any, error) {
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0)
	for rows.Next() {
		cells := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range cells {
			ptrs[i] = &cells[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := make(map[string]any, len(cols))
		for i, c := range cols {
			switch val := cells[i].(type) {
			case []byte:
				m[c] = string(val)
			default:
				m[c] = val
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func newKey() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "dbk_" + hex.EncodeToString(b), nil
}

// ---------- 鉴权 ----------

func ownerPrincipal(r *http.Request, db *sql.DB) (string, error) {
	principal := tianaauth.PrincipalID(r.Context())
	if principal == "" {
		return "", errors.New("未登录")
	}
	params, err := function.ReadConfig()
	if err != nil {
		return "", err
	}
	owner, _ := params.Get("OWNER_PRINCIPAL_ID")
	if owner == "" {
		owner = getSetting(r.Context(), db, "owner_principal", "")
	}
	if owner == "" {
		// 首次进入的管理员认领所有权
		_ = setSetting(r.Context(), db, "owner_principal", principal)
		owner = principal
	}
	_ = owner
	return principal, nil
}

// 所有者身份的权威来源：优先函数参数 OWNER_PRINCIPAL_ID，其次 settings 表。
// 参数存在时同步回填 settings，避免两处判断不一致导致管理员被 403。
func expectedOwner(ctx context.Context, db *sql.DB) string {
	if db == nil {
		if params, err := function.ReadConfig(); err == nil {
			if v, _ := params.Get("OWNER_PRINCIPAL_ID"); v != "" {
				return v
			}
		}
		return ""
	}
	if params, err := function.ReadConfig(); err == nil {
		if v, _ := params.Get("OWNER_PRINCIPAL_ID"); v != "" {
			if getSetting(ctx, db, "owner_principal", "") != v {
				_ = setSetting(ctx, db, "owner_principal", v)
			}
			return v
		}
	}
	return getSetting(ctx, db, "owner_principal", "")
}

func ownerOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		db, err := openDB(ctx)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "数据库不可用: " + err.Error()})
			return
		}
		principal, err := ownerPrincipal(r, db)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": err.Error()})
			return
		}
		owner := expectedOwner(ctx, db)
		if owner == "" {
			_ = setSetting(ctx, db, "owner_principal", principal)
			owner = principal
		}
		if principal != owner {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "仅管理员本人可访问"})
			return
		}
		next(w, r)
	}
}

// 管理控制台可能来自多个 Web 应用（原控制台 + 新增的 API 控制台），逐个尝试验签
func webIDs() []string {
	params, err := function.ReadConfig()
	if err != nil {
		return nil
	}
	var ids []string
	extra, _ := params.Get("TIANA_WEB_IDS")
	primary, _ := params.Get("TIANA_WEB_ID")
	for _, raw := range []string{extra, primary} {
		for _, part := range strings.Split(raw, ",") {
			part = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(part), "web-"))
			if part != "" {
				ids = append(ids, part)
			}
		}
	}
	seen := map[string]bool{}
	out := ids[:0]
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func serveWithAuth(w http.ResponseWriter, r *http.Request, next http.Handler, ids []string) {
	if len(ids) == 0 {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "TIANA_WEB_ID 未配置"})
		return
	}
	lastCode := http.StatusUnauthorized
	for _, id := range ids {
		h, err := tianaauth.RequireUser(id, next)
		if err != nil {
			continue
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code == http.StatusUnauthorized || rec.Code == http.StatusForbidden {
			lastCode = rec.Code
			continue
		}
		for k, vs := range rec.Header() {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
		return
	}
	writeJSON(w, lastCode, map[string]string{"error": "未登录或会话无效"})
}

// ---------- 规则 ----------

type rule struct {
	Category string   `json:"category"`
	Words    []string `json:"words"`
}

func loadRules(ctx context.Context, db *sql.DB) []rule {
	raw := getSetting(ctx, db, "rules", defaultRulesJSON)
	var rules []rule
	if err := json.Unmarshal([]byte(raw), &rules); err != nil {
		_ = json.Unmarshal([]byte(defaultRulesJSON), &rules)
	}
	return rules
}

func matchRule(subject string, rules []rule) (category, word string) {
	low := strings.ToLower(subject)
	for _, ru := range rules {
		for _, w := range ru.Words {
			if strings.Contains(low, strings.ToLower(w)) {
				return ru.Category, w
			}
		}
	}
	return "", ""
}

// ---------- 业务处理 ----------

func handleMe(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	db, _ := openDB(ctx)
	principal := tianaauth.PrincipalID(ctx)
	owner := expectedOwner(ctx, db)
	writeJSON(w, http.StatusOK, map[string]any{
		"principal_id": principal,
		"is_owner":     principal == owner,
	})
}

func handleOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	db, err := openDB(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	out := map[string]any{}

	var totalEarned, totalClaimed int64
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(SUM(earned_milli),0), COALESCE(SUM(claimed_milli),0) FROM api_keys`).Scan(&totalEarned, &totalClaimed)
	out["total_earned_milli"] = totalEarned
	out["total_claimed_milli"] = totalClaimed
	out["pending_milli"] = totalEarned - totalClaimed

	counts := map[string]int64{}
	rows, _ := db.QueryContext(ctx, `SELECT status, COUNT(*) FROM api_keys GROUP BY status`)
	if rows != nil {
		for rows.Next() {
			var s string
			var n int64
			_ = rows.Scan(&s, &n)
			counts[s] = n
		}
		rows.Close()
	}
	out["key_counts"] = counts

	vCounts := map[string]int64{}
	vrows, _ := db.QueryContext(ctx, `SELECT status, COUNT(*) FROM violations GROUP BY status`)
	if vrows != nil {
		for vrows.Next() {
			var s string
			var n int64
			_ = vrows.Scan(&s, &n)
			vCounts[s] = n
		}
		vrows.Close()
	}
	out["violation_counts"] = vCounts

	recent, _ := listViolations(ctx, db, "", 10)
	out["recent_violations"] = recent
	writeJSON(w, http.StatusOK, out)
}

func listKeys(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	db, err := openDB(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	rows, err := db.QueryContext(ctx, `
		SELECT id, name, api_key, daily_quota, plan, status, calls_used,
		       earned_milli, claimed_milli, banned_at, COALESCE(ban_reason,''),
		       created_at, COALESCE(note,''),
		       COALESCE(model,'devagentbro'), COALESCE(quota_mode,'daily'),
		       COALESCE(quota_limit,50), COALESCE(quota_used,0),
		       COALESCE(quota_reset_at,0), COALESCE(last_called_at,0)
		FROM api_keys ORDER BY id DESC`)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	defer rows.Close()
	list, err := rowsToMaps(rows)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": list})
}

type modelRow struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Upstream  string `json:"upstream"`
	Path      string `json:"path"`
	AuthParam string `json:"auth_param"`
	Status    string `json:"status"`
	Note      string `json:"note"`
	Defaults  string `json:"defaults"`
	Kind      string `json:"kind"`
	KB        string `json:"kb"`
}

func loadModels(ctx context.Context, db *sql.DB) ([]modelRow, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT id, name, upstream, path, COALESCE(auth_param,''), status, COALESCE(note,''), COALESCE(defaults,''), COALESCE(kind,'plain'), COALESCE(kb,'') FROM models ORDER BY created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []modelRow
	for rows.Next() {
		var m modelRow
		if err := rows.Scan(&m.ID, &m.Name, &m.Upstream, &m.Path, &m.AuthParam, &m.Status, &m.Note, &m.Defaults, &m.Kind, &m.KB); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func getModel(ctx context.Context, db *sql.DB, id string) (*modelRow, error) {
	var m modelRow
	err := db.QueryRowContext(ctx,
		`SELECT id, name, upstream, path, COALESCE(auth_param,''), status, COALESCE(note,''), COALESCE(defaults,''), COALESCE(kind,'plain'), COALESCE(kb,'') FROM models WHERE id = ?`, id).
		Scan(&m.ID, &m.Name, &m.Upstream, &m.Path, &m.AuthParam, &m.Status, &m.Note, &m.Defaults, &m.Kind, &m.KB)
	if err != nil {
		return nil, err
	}
	return &m, nil
}

func handleModels(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	db, err := openDB(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	switch r.Method {
	case http.MethodGet:
		list, err := loadModels(ctx, db)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"models": list})
	case http.MethodPost:
		var body modelRow
		if err := decodeBody(r, &body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体无效"})
			return
		}
		body.ID = strings.TrimSpace(body.ID)
		body.Name = strings.TrimSpace(body.Name)
		body.Upstream = strings.TrimSpace(strings.TrimSuffix(body.Upstream, "/"))
		body.Path = strings.TrimSpace(body.Path)
		if body.Path == "" {
			body.Path = "/api/chat"
		}
		if body.Status == "" {
			body.Status = "active"
		}
		if body.Kind == "" {
			body.Kind = "plain"
		}
		if body.Kind != "plain" && body.Kind != "expert" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "kind 只能是 plain 或 expert"})
			return
		}
		if body.Kind == "expert" {
			if _, ok := expertVariants[body.KB]; !ok {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "专家变体需要合法的 kb（security/ai/code/geo/meteo/edu/stats）"})
				return
			}
		} else {
			body.KB = ""
		}
		if body.ID == "" || body.Name == "" || body.Upstream == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "id / name / upstream 不能为空"})
			return
		}
		if !strings.HasPrefix(body.Upstream, "http://") && !strings.HasPrefix(body.Upstream, "https://") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "upstream 必须是 http(s) 地址"})
			return
		}
		now := time.Now().Unix()
		_, err := db.ExecContext(ctx,
			`INSERT INTO models(id, name, upstream, path, auth_param, status, note, defaults, kind, kb, created_at)
			 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(id) DO UPDATE SET name=excluded.name, upstream=excluded.upstream,
			   path=excluded.path, auth_param=excluded.auth_param, status=excluded.status,
			   note=excluded.note, defaults=excluded.defaults, kind=excluded.kind, kb=excluded.kb`,
			body.ID, body.Name, body.Upstream, body.Path, body.AuthParam, body.Status, body.Note, body.Defaults, body.Kind, body.KB, now)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"result": "ok", "model": body})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "方法不支持"})
	}
}

func handleModelDelete(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := strings.TrimPrefix(r.URL.Path, "/api/models/")
	id = strings.TrimSuffix(id, "/delete")
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "缺少模型 ID"})
		return
	}
	db, err := openDB(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	var used int
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_keys WHERE model = ?`, id).Scan(&used)
	if used > 0 {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "仍有 1 个以上密钥绑定该模型，请先改绑或改为停用"})
		return
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM models WHERE id = ?`, id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"result": "ok"})
}

func normalizeQuota(mode string, limit int) (string, int, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "daily"
	}
	switch mode {
	case "unlimited":
		return "unlimited", 0, nil
	case "daily", "total":
		if limit <= 0 {
			return "", 0, errors.New("额度必须大于 0，或选择「无限」")
		}
		return mode, limit, nil
	default:
		return "", 0, errors.New("quota_mode 只能是 daily / total / unlimited")
	}
}

func createKey(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var body struct {
		Name       string `json:"name"`
		Model      string `json:"model"`
		QuotaMode  string `json:"quota_mode"`
		QuotaLimit int    `json:"quota_limit"`
		DailyQuota int    `json:"daily_quota"`
		Note       string `json:"note"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体无效"})
		return
	}
	body.Name = strings.TrimSpace(body.Name)
	if body.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "API 名称不能为空"})
		return
	}
	db, err := openDB(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	modelID := strings.TrimSpace(body.Model)
	if modelID == "" {
		modelID = "devagentbro"
	}
	if _, err := getModel(ctx, db, modelID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "模型不存在: " + modelID})
		return
	}
	// 兼容旧前端：只传 daily_quota 时按每日额度处理
	if body.QuotaMode == "" && body.QuotaLimit == 0 && body.DailyQuota > 0 {
		body.QuotaMode = "daily"
		body.QuotaLimit = body.DailyQuota
	}
	mode, limit, err := normalizeQuota(body.QuotaMode, body.QuotaLimit)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	key, err := newKey()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "生成密钥失败"})
		return
	}
	now := time.Now().Unix()
	legacyDaily := limit
	if mode == "unlimited" {
		legacyDaily = 0
	}
	res, err := db.ExecContext(ctx,
		`INSERT INTO api_keys(name, api_key, daily_quota, plan, status, created_at, note,
		    model, quota_mode, quota_limit, quota_used, quota_reset_at)
		 VALUES(?, ?, ?, 'bro-free', 'active', ?, ?, ?, ?, ?, 0, 0)`,
		body.Name, key, legacyDaily, now, body.Note, modelID, mode, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	id, _ := res.LastInsertId()
	writeJSON(w, http.StatusOK, map[string]any{
		"id": id, "name": body.Name, "api_key": key,
		"model": modelID, "quota_mode": mode, "quota_limit": limit,
		"daily_quota": legacyDaily, "plan": "bro-free", "status": "active",
		"created_at": now, "note": body.Note,
	})
}

func pathID(r *http.Request) (int64, error) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/"), "/")
	// /api/keys/123/ban -> [keys 123 ban]
	if len(parts) < 2 {
		return 0, errors.New("缺少资源 ID")
	}
	return strconv.ParseInt(parts[1], 10, 64)
}

func updateKey(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := pathID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	var body struct {
		Model      *string `json:"model"`
		QuotaMode  *string `json:"quota_mode"`
		QuotaLimit *int    `json:"quota_limit"`
		Note       *string `json:"note"`
		Name       *string `json:"name"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体无效"})
		return
	}
	db, err := openDB(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	var curMode string
	var curLimit int
	if err := db.QueryRowContext(ctx, `SELECT quota_mode, quota_limit FROM api_keys WHERE id = ?`, id).
		Scan(&curMode, &curLimit); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "密钥不存在"})
		return
	}
	if body.Model != nil {
		modelID := strings.TrimSpace(*body.Model)
		if _, err := getModel(ctx, db, modelID); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "模型不存在: " + modelID})
			return
		}
		_, _ = db.ExecContext(ctx, `UPDATE api_keys SET model = ? WHERE id = ?`, modelID, id)
	}
	if body.QuotaMode != nil || body.QuotaLimit != nil {
		mode := curMode
		limit := curLimit
		if body.QuotaMode != nil {
			mode = *body.QuotaMode
		}
		if body.QuotaLimit != nil {
			limit = *body.QuotaLimit
		}
		mode, limit, err = normalizeQuota(mode, limit)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if _, err := db.ExecContext(ctx,
			`UPDATE api_keys SET quota_mode = ?, quota_limit = ?, daily_quota = ? WHERE id = ?`, mode, limit, limit, id); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	}
	if body.Note != nil {
		_, _ = db.ExecContext(ctx, `UPDATE api_keys SET note = ? WHERE id = ?`, *body.Note, id)
	}
	if body.Name != nil && strings.TrimSpace(*body.Name) != "" {
		_, _ = db.ExecContext(ctx, `UPDATE api_keys SET name = ? WHERE id = ?`, strings.TrimSpace(*body.Name), id)
	}
	writeJSON(w, http.StatusOK, map[string]string{"result": "ok"})
}

func resetKeyQuota(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := pathID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	db, err := openDB(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if _, err := db.ExecContext(ctx, `UPDATE api_keys SET quota_used = 0, quota_reset_at = ? WHERE id = ?`, time.Now().Unix(), id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"result": "ok"})
}

func setKeyStatus(w http.ResponseWriter, r *http.Request, ban bool) {
	ctx := r.Context()
	id, err := pathID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	var body struct {
		Reason string `json:"reason"`
		Note   string `json:"note"`
	}
	_ = decodeBody(r, &body)
	db, err := openDB(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	now := time.Now().Unix()
	if ban {
		reason := strings.TrimSpace(body.Reason)
		if reason == "" {
			reason = body.Note
		}
		_, err = db.ExecContext(ctx,
			`UPDATE api_keys SET status='banned', banned_at=?, ban_reason=? WHERE id=?`, now, reason, id)
	} else {
		_, err = db.ExecContext(ctx,
			`UPDATE api_keys SET status='active', banned_at=NULL, ban_reason=NULL WHERE id=?`, id)
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"result": "ok"})
}

func banKey(w http.ResponseWriter, r *http.Request) { setKeyStatus(w, r, true) }

func listViolations(ctx context.Context, db *sql.DB, status string, limit int) ([]map[string]any, error) {
	if limit <= 0 {
		limit = 200
	}
	var rows *sql.Rows
	var err error
	if status != "" {
		rows, err = db.QueryContext(ctx, `
			SELECT id, created_at, api_key_id, COALESCE(api_key_name,''), channel, subject,
			       matched_rule, COALESCE(rule_category,''), severity, status, action,
			       COALESCE(handled_at,0), COALESCE(note,'')
			FROM violations WHERE status = ? ORDER BY id DESC LIMIT ?`, status, limit)
	} else {
		rows, err = db.QueryContext(ctx, `
			SELECT id, created_at, api_key_id, COALESCE(api_key_name,''), channel, subject,
			       matched_rule, COALESCE(rule_category,''), severity, status, action,
			       COALESCE(handled_at,0), COALESCE(note,'')
			FROM violations ORDER BY id DESC LIMIT ?`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return rowsToMaps(rows)
}

func handleViolations(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	db, err := openDB(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	status := r.URL.Query().Get("status")
	list, err := listViolations(ctx, db, status, 200)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"violations": list})
}

func handleViolationDecision(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := pathID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	var body struct {
		Action string `json:"action"` // ban | clear
		Note   string `json:"note"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体无效"})
		return
	}
	db, err := openDB(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	var keyID sql.NullInt64
	var status string
	err = db.QueryRowContext(ctx, `SELECT api_key_id, status FROM violations WHERE id=?`, id).Scan(&keyID, &status)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "违规记录不存在"})
		return
	}
	now := time.Now().Unix()
	switch body.Action {
	case "ban":
		_, _ = db.ExecContext(ctx,
			`UPDATE violations SET status='actioned', action='manual-ban', handled_at=?, note=? WHERE id=?`, now, body.Note, id)
		if keyID.Valid {
			_, _ = db.ExecContext(ctx,
				`UPDATE api_keys SET status='banned', banned_at=?, ban_reason=? WHERE id=?`, now, "管理员手动封号："+body.Note, keyID.Int64)
		}
	case "clear":
		_, _ = db.ExecContext(ctx,
			`UPDATE violations SET status='cleared', action='clear', handled_at=?, note=? WHERE id=?`, now, body.Note, id)
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "action 必须为 ban 或 clear"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"result": "ok"})
}

func handleSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	db, err := openDB(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if r.Method == http.MethodGet {
		mode := getSetting(ctx, db, "mode", "auto")
		price := getSetting(ctx, db, "unit_price_milli", "67")
		rules := loadRules(ctx, db)
		writeJSON(w, http.StatusOK, map[string]any{"mode": mode, "unit_price_milli": price, "rules": rules})
		return
	}
	var body struct {
		Mode           string `json:"mode"`
		UnitPriceMilli int64  `json:"unit_price_milli"`
		Rules          []rule `json:"rules"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体无效"})
		return
	}
	if body.Mode != "auto" && body.Mode != "manual" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "mode 必须为 auto 或 manual"})
		return
	}
	if body.UnitPriceMilli < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "单价不能为负"})
		return
	}
	_ = setSetting(ctx, db, "mode", body.Mode)
	_ = setSetting(ctx, db, "unit_price_milli", strconv.FormatInt(body.UnitPriceMilli, 10))
	if body.Rules != nil {
		raw, _ := json.Marshal(body.Rules)
		_ = setSetting(ctx, db, "rules", string(raw))
	}
	writeJSON(w, http.StatusOK, map[string]string{"result": "ok"})
}

func handleEarnings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	db, err := openDB(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	eRows, _ := db.QueryContext(ctx, `SELECT id, created_at, api_key_id, calls, amount_milli, source FROM earnings ORDER BY id DESC LIMIT 200`)
	var earnings []map[string]any
	if eRows != nil {
		earnings, _ = rowsToMaps(eRows)
		eRows.Close()
	}
	pRows, _ := db.QueryContext(ctx, `SELECT id, created_at, amount_milli, method, COALESCE(note,'') FROM payouts ORDER BY id DESC LIMIT 200`)
	var payouts []map[string]any
	if pRows != nil {
		payouts, _ = rowsToMaps(pRows)
		pRows.Close()
	}
	var totalEarned, totalClaimed int64
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(SUM(earned_milli),0), COALESCE(SUM(claimed_milli),0) FROM api_keys`).Scan(&totalEarned, &totalClaimed)
	writeJSON(w, http.StatusOK, map[string]any{
		"earnings":            earnings,
		"payouts":             payouts,
		"total_earned_milli":  totalEarned,
		"total_claimed_milli": totalClaimed,
		"pending_milli":       totalEarned - totalClaimed,
	})
}

func handleClaim(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	db, err := openDB(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT id, earned_milli, claimed_milli FROM api_keys`)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	var pending int64
	type row struct{ id, earned, claimed int64 }
	var items []row
	for rows.Next() {
		var it row
		_ = rows.Scan(&it.id, &it.earned, &it.claimed)
		diff := it.earned - it.claimed
		if diff > 0 {
			items = append(items, it)
			pending += diff
		}
	}
	rows.Close()
	if pending <= 0 {
		writeJSON(w, http.StatusOK, map[string]any{"claimed_milli": 0, "note": "没有待领取的收益"})
		return
	}
	now := time.Now().Unix()
	for _, it := range items {
		_, _ = tx.ExecContext(ctx, `UPDATE api_keys SET claimed_milli = earned_milli WHERE id=?`, it.id)
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO payouts(created_at, amount_milli, method, note) VALUES(?, ?, 'manual', '管理员领取')`, now, pending)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	pid, _ := res.LastInsertId()
	_ = tx.Commit()
	writeJSON(w, http.StatusOK, map[string]any{"payout_id": pid, "claimed_milli": pending, "claimed_at": now})
}

func handleCalls(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	db, err := openDB(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	limit := 100
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 500 {
			limit = n
		}
	}
	rows, err := db.QueryContext(ctx,
		`SELECT id, created_at, COALESCE(api_key_id,0), COALESCE(key_name,''), COALESCE(model,''),
		        status_code, latency_ms, COALESCE(error,'')
		 FROM api_calls ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	defer rows.Close()
	list, err := rowsToMaps(rows)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"calls": list})
}

// ---------- 内部上报（网关侧调用，共享密钥鉴权） ----------

func reportAuthorized(r *http.Request) bool {
	params, err := function.ReadConfig()
	if err != nil {
		return false
	}
	key, _ := params.Get("REPORT_KEY")
	if key == "" {
		return false
	}
	return r.Header.Get("X-Report-Key") == key
}

func handleInternalReport(w http.ResponseWriter, r *http.Request) {
	if !reportAuthorized(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "上报密钥无效"})
		return
	}
	ctx := r.Context()
	var body struct {
		APIKey  string `json:"api_key"`
		Name    string `json:"name"`
		Subject string `json:"subject"`
		Channel string `json:"channel"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体无效"})
		return
	}
	db, err := openDB(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	rules := loadRules(ctx, db)
	category, word := matchRule(body.Subject, rules)
	if word == "" {
		writeJSON(w, http.StatusOK, map[string]any{"recorded": false, "matched": ""})
		return
	}
	// 查找关联 Key
	var keyID sql.NullInt64
	var keyName string
	var status string
	if body.APIKey != "" {
		_ = db.QueryRowContext(ctx, `SELECT id, name, status FROM api_keys WHERE api_key=?`, body.APIKey).
			Scan(&keyID, &keyName, &status)
	}
	if body.Name != "" {
		keyName = body.Name
	}
	mode := getSetting(ctx, db, "mode", "auto")
	now := time.Now().Unix()
	autoBanned := false
	action := ""
	vStatus := "pending"
	if mode == "auto" && keyID.Valid && status == "active" {
		action = "auto-ban"
		vStatus = "actioned"
		_, _ = db.ExecContext(ctx,
			`UPDATE api_keys SET status='banned', banned_at=?, ban_reason=? WHERE id=?`,
			now, "自动封号：命中违规词 "+word, keyID.Int64)
		autoBanned = true
	}
	_, err = db.ExecContext(ctx,
		`INSERT INTO violations(created_at, api_key_id, api_key_name, channel, subject, matched_rule, rule_category, status, action, note)
		 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, '')`,
		now, keyID, keyName, body.Channel, body.Subject, word, category, vStatus, action)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"recorded": true, "category": category, "matched": word,
		"auto_banned": autoBanned, "mode": mode,
	})
}

func handleInternalUsage(w http.ResponseWriter, r *http.Request) {
	if !reportAuthorized(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "上报密钥无效"})
		return
	}
	ctx := r.Context()
	var body struct {
		APIKey string `json:"api_key"`
		Calls  int64  `json:"calls"`
	}
	if err := decodeBody(r, &body); err != nil || body.Calls <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体无效"})
		return
	}
	db, err := openDB(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	var keyID int64
	var status string
	_ = db.QueryRowContext(ctx, `SELECT id, status FROM api_keys WHERE api_key=?`, body.APIKey).Scan(&keyID, &status)
	if keyID == 0 || status != "active" {
		writeJSON(w, http.StatusOK, map[string]any{"accrued": false, "reason": "key 不存在或已封禁"})
		return
	}
	price, _ := strconv.ParseInt(getSetting(ctx, db, "unit_price_milli", "67"), 10, 64)
	amount := body.Calls * price
	now := time.Now().Unix()
	_, _ = db.ExecContext(ctx,
		`UPDATE api_keys SET calls_used = calls_used + ?, earned_milli = earned_milli + ? WHERE id=?`,
		body.Calls, amount, keyID)
	_, _ = db.ExecContext(ctx,
		`INSERT INTO earnings(created_at, api_key_id, calls, amount_milli, source) VALUES(?, ?, ?, ?, 'gateway')`,
		now, keyID, body.Calls, amount)
	writeJSON(w, http.StatusOK, map[string]any{"accrued": true, "amount_milli": amount, "calls": body.Calls})
}

// ---------- 对外开放网关 ----------

const daySeconds = 86400

type openKey struct {
	ID         int64
	Name       string
	Key        string
	Status     string
	Model      string
	QuotaMode  string
	QuotaLimit int64
	QuotaUsed  int64
	ResetAt    int64
}

func dayStart(unix int64) int64 { return unix - unix%daySeconds }

func resolveOpenKey(ctx context.Context, db *sql.DB, raw string) (*openKey, error) {
	var k openKey
	err := db.QueryRowContext(ctx, `
		SELECT id, name, api_key, status, COALESCE(model,'devagentbro'),
		       COALESCE(quota_mode,'daily'), COALESCE(quota_limit,50),
		       COALESCE(quota_used,0), COALESCE(quota_reset_at,0)
		FROM api_keys WHERE api_key = ?`, raw).
		Scan(&k.ID, &k.Name, &k.Key, &k.Status, &k.Model, &k.QuotaMode, &k.QuotaLimit, &k.QuotaUsed, &k.ResetAt)
	if err != nil {
		return nil, errors.New("密钥无效")
	}
	return &k, nil
}

func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if strings.HasPrefix(strings.ToLower(h), "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	if v := r.Header.Get("X-Api-Key"); v != "" {
		return strings.TrimSpace(v)
	}
	return strings.TrimSpace(r.URL.Query().Get("api_key"))
}

func writeOpenError(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, map[string]any{"error": map[string]string{"code": errCode, "message": msg}})
}

func openCORS(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Api-Key")
	h.Set("Access-Control-Allow-Methods", "POST, GET, OPTIONS")
}

func handleOpenChat(w http.ResponseWriter, r *http.Request) {
	openCORS(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		writeOpenError(w, http.StatusMethodNotAllowed, "method_not_allowed", "仅支持 POST")
		return
	}
	ctx := r.Context()
	db, err := openDB(ctx)
	if err != nil {
		writeOpenError(w, http.StatusInternalServerError, "backend_error", "数据库不可用")
		return
	}
	token := bearerToken(r)
	if token == "" {
		writeOpenError(w, http.StatusUnauthorized, "missing_key", "缺少 Authorization: Bearer <API_KEY>")
		return
	}
	k, err := resolveOpenKey(ctx, db, token)
	if err != nil {
		writeOpenError(w, http.StatusUnauthorized, "invalid_key", "密钥无效")
		return
	}
	if k.Status != "active" {
		writeOpenError(w, http.StatusForbidden, "key_disabled", "该密钥已被封禁或停用")
		return
	}
	// 额度检查（daily 跨日重置）
	now := time.Now().Unix()
	used := k.QuotaUsed
	if k.QuotaMode == "daily" && dayStart(now) > dayStart(k.ResetAt) {
		used = 0
		_, _ = db.ExecContext(ctx, `UPDATE api_keys SET quota_used = 0, quota_reset_at = ? WHERE id = ?`, now, k.ID)
	}
	if k.QuotaMode != "unlimited" && used >= k.QuotaLimit {
		left := int64(0)
		msg := "今日免费额度已用完"
		if k.QuotaMode == "daily" {
			msg = "今日免费 " + strconv.FormatInt(k.QuotaLimit, 10) + " 次已用完，UTC 0 点自动重置。需要不间断使用请升级为付费密钥。"
		} else {
			msg = "该密钥的 " + strconv.FormatInt(k.QuotaLimit, 10) + " 次额度已用完，继续使用请升级为付费密钥。"
		}
		w.Header().Set("X-DevAgent-Quota-Left", strconv.FormatInt(left, 10))
		writeJSON(w, http.StatusPaymentRequired, map[string]any{"error": map[string]any{
			"code":     "quota_exceeded",
			"message":  msg,
			"quota_mode": k.QuotaMode,
			"quota_limit": k.QuotaLimit,
			"quota_used": used,
			"upgrade":  true,
		}})
		return
	}
	bodyBytes, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeOpenError(w, http.StatusBadRequest, "bad_request", "读取请求体失败")
		return
	}
	if len(bytes.TrimSpace(bodyBytes)) == 0 {
		writeOpenError(w, http.StatusBadRequest, "bad_request", "请求体为空")
		return
	}
	m, err := getModel(ctx, db, k.Model)
	if err != nil || m.Status != "active" {
		writeOpenError(w, http.StatusServiceUnavailable, "model_unavailable", "绑定的模型不可用")
		return
	}
	// multiplex：请求体里的 model 决定实际走哪个产品（仅发给持有该密钥的人）
	if m.ID == "multiplex" {
		var p map[string]any
		_ = json.Unmarshal(bodyBytes, &p)
		want, _ := p["model"].(string)
		if want == "" {
			want, _ = p["route"].(string)
		}
		want = strings.TrimSpace(want)
		if want == "" || want == "multiplex" {
			writeOpenError(w, http.StatusBadRequest, "bad_request", "multiplex 需要在请求体 model 里指定要用的产品")
			return
		}
		rm, gerr := getModel(ctx, db, want)
		if gerr != nil || rm.Status != "active" {
			writeOpenError(w, http.StatusBadRequest, "model_unavailable", "指定的产品不可用："+want)
			return
		}
		m = rm
	}
	// 按模型默认参数补齐请求体（例如上游要求 base / model 字段）
	if strings.TrimSpace(m.Defaults) != "" {
		var payload map[string]any
		var defaults map[string]any
		if json.Unmarshal(bodyBytes, &payload) == nil && json.Unmarshal([]byte(m.Defaults), &defaults) == nil {
			changed := false
			for key, val := range defaults {
				if key == "force_model" {
					if v, ok := val.(string); ok && v != "" {
						payload["model"] = v
						changed = true
					}
					continue
				}
				if _, ok := payload[key]; !ok {
					payload[key] = val
					changed = true
				}
			}
			if changed {
				if merged, err := json.Marshal(payload); err == nil {
					bodyBytes = merged
				}
			}
		}
	}
	var kbHits []kbHit
	kbQuery := ""
	// 专家变体：回答前先检索绑定的知识库，把教材原文作为参考资料一起送上去
	if m.Kind == "expert" && m.KB != "" {
		var payload map[string]any
		_ = json.Unmarshal(bodyBytes, &payload)
		query := lastUserText(payload)
		hits, herr := searchKB(ctx, m.KB, query, 5)
		kbHits = hits
		kbQuery = query
		if herr != nil {
			writeOpenError(w, http.StatusServiceUnavailable, "kb_unavailable", "知识库暂不可用："+herr.Error())
			return
		}
		if isRetrieveOnly(payload) {
			price, _ := strconv.ParseInt(getSetting(ctx, db, "unit_price_milli", "67"), 10, 64)
			_, _ = db.ExecContext(ctx,
				`UPDATE api_keys SET quota_used = quota_used + 1, calls_used = calls_used + 1,
				   earned_milli = earned_milli + ?, last_called_at = ? WHERE id = ?`, price, now, k.ID)
			_, _ = db.ExecContext(ctx,
				`INSERT INTO api_calls(created_at, api_key_id, key_name, model, status_code, latency_ms, error)
				 VALUES(?, ?, ?, ?, 200, 0, 'retrieve_only')`, now, k.ID, k.Name, k.Model)
			writeJSON(w, http.StatusOK, map[string]any{
				"model":        m.ID,
				"variant":      m.KB,
				"variant_name": expertVariants[m.KB],
				"query":        query,
				"hits":         hits,
				"answer":       nil,
				"note":         "retrieve_only 模式只返回教材原文片段，不经过生成模型",
			})
			return
		}
		if kbOnly(m.Defaults) {
			answer := composeKBAnswer(query, hits)
			price, _ := strconv.ParseInt(getSetting(ctx, db, "unit_price_milli", "67"), 10, 64)
			_, _ = db.ExecContext(ctx,
				`UPDATE api_keys SET quota_used = quota_used + 1, calls_used = calls_used + 1,
				   earned_milli = earned_milli + ?, last_called_at = ? WHERE id = ?`, price, now, k.ID)
			_, _ = db.ExecContext(ctx,
				`INSERT INTO api_calls(created_at, api_key_id, key_name, model, status_code, latency_ms, error)
				 VALUES(?, ?, ?, ?, 200, 0, 'kb_answer')`, now, k.ID, k.Name, k.Model)
			writeOpenChatAnswer(w, m, answer, hits)
			return
		}
		if len(hits) > 0 {
			if merged, ok := injectRAG(payload, buildContext(hits)); ok {
				bodyBytes = merged
			}
		}
		w.Header().Set("X-DevAgent-Retrieved", strconv.Itoa(len(hits)))
	}
	// 违规检测（与既有规则一致）
	rules := loadRules(ctx, db)
	if category, word := matchRule(string(bodyBytes), rules); word != "" {
		mode := getSetting(ctx, db, "mode", "auto")
		vStatus, action := "pending", ""
		if mode == "auto" {
			vStatus, action = "actioned", "auto-ban"
			_, _ = db.ExecContext(ctx,
				`UPDATE api_keys SET status='banned', banned_at=?, ban_reason=? WHERE id=?`,
				now, "自动封号：命中违规词 "+word, k.ID)
		}
		_, _ = db.ExecContext(ctx,
			`INSERT INTO violations(created_at, api_key_id, api_key_name, channel, subject, matched_rule, rule_category, status, action, note)
			 VALUES(?, ?, ?, 'open-gateway', ?, ?, ?, ?, ?, '')`,
			now, k.ID, k.Name, truncate(string(bodyBytes), 200), word, category, vStatus, action)
		writeOpenError(w, http.StatusForbidden, "policy_violation", "请求内容命中平台禁止规则（"+category+"），已记录")
		return
	}
	upstreamURL := strings.TrimSuffix(m.Upstream, "/") + m.Path
	authToken := ""
	if m.AuthParam != "" {
		if params, perr := function.ReadConfig(); perr == nil {
			if v, _ := params.Get(m.AuthParam); v != "" {
				authToken = v
			}
		}
	}
	// 本机蒸馏 bro 桥接：
	//   BRIDGE_URL 有值 → 直接走隧道（cloudflared / localtunnel）调本地 devagentbro:latest；
	//   BRIDGE_URL 为空、BRIDGE_TOKEN 有值 → 走“排队取答”：问题写入 bridge_jobs，
	//   本机的 bro_agent.py 长轮询取走、用本地模型生成后回填，函数这边等结果。
	// 两种方式在本机离线时都会回落知识库直答。
	bridgeMode := false
	queueMode := false
	if m.ID != "multiplex" {
		if params, perr := function.ReadConfig(); perr == nil {
			bt, _ := params.Get("BRIDGE_TOKEN")
			if bu, _ := params.Get("BRIDGE_URL"); strings.TrimSpace(bu) != "" {
				upstreamURL = strings.TrimSuffix(strings.TrimSpace(bu), "/") + "/v1/chat/completions"
				bridgeMode = true
				if bt != "" {
					authToken = bt
				}
			} else if strings.TrimSpace(bt) != "" {
				queueMode = true
			}
		}
	}
	if queueMode {
		answer, ok := askBroQueue(ctx, db, m, bodyBytes, 240*time.Second)
		if ok {
			price, _ := strconv.ParseInt(getSetting(ctx, db, "unit_price_milli", "67"), 10, 64)
			_, _ = db.ExecContext(ctx,
				`UPDATE api_keys SET quota_used = quota_used + 1, calls_used = calls_used + 1,
				   earned_milli = earned_milli + ?, last_called_at = ? WHERE id = ?`, price, now, k.ID)
			_, _ = db.ExecContext(ctx,
				`INSERT INTO api_calls(created_at, api_key_id, key_name, model, status_code, latency_ms, error)
				 VALUES(?, ?, ?, ?, 200, 0, 'bridge_queue')`, now, k.ID, k.Name, k.Model)
			writeOpenChatAnswer(w, m, answer, kbHits)
			return
		}
		if m.Kind == "expert" && m.KB != "" {
			answer := composeKBAnswer(kbQuery, kbHits)
			_, _ = db.ExecContext(ctx,
				`INSERT INTO api_calls(created_at, api_key_id, key_name, model, status_code, latency_ms, error)
				 VALUES(?, ?, ?, ?, 200, 0, 'kb_fallback_queue')`, now, k.ID, k.Name, k.Model)
			writeOpenChatAnswer(w, m, answer, kbHits)
			return
		}
		writeOpenError(w, http.StatusGatewayTimeout, "upstream_timeout", "本机模型没有在时限内回应，请稍后再试")
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, upstreamURL, bytes.NewReader(bodyBytes))
	if err != nil {
		writeOpenError(w, http.StatusInternalServerError, "backend_error", "构造上游请求失败")
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if authToken != "" {
		req.Header.Set("Authorization", "Bearer "+authToken)
	}
	if bridgeMode {
		req.Header.Set("X-Bridge-Key", authToken)
	}
	client := &http.Client{Timeout: 110 * time.Second}
	started := time.Now()
	resp, err := client.Do(req)
	elapsed := time.Since(started).Milliseconds()
	if err != nil && m.Kind == "expert" && m.KB != "" {
		// 本机 bro 没开或隧道断了：退回知识库直答，保证还能给出有出处的要点
		answer := composeKBAnswer(kbQuery, kbHits)
		_, _ = db.ExecContext(ctx,
			`INSERT INTO api_calls(created_at, api_key_id, key_name, model, status_code, latency_ms, error)
			 VALUES(?, ?, ?, ?, 200, ?, 'kb_fallback')`, now, k.ID, k.Name, k.Model, elapsed)
		writeOpenChatAnswer(w, m, answer, kbHits)
		return
	}
	if err != nil {
		_, _ = db.ExecContext(ctx,
			`INSERT INTO api_calls(created_at, api_key_id, key_name, model, status_code, latency_ms, error)
			 VALUES(?, ?, ?, ?, 0, ?, ?)`, now, k.ID, k.Name, k.Model, elapsed, truncate(err.Error(), 200))
		writeOpenError(w, http.StatusBadGateway, "upstream_error", "上游调用失败: "+err.Error())
		return
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))

	// 上游返回错误（401/402/429/5xx 等）时，专家模型退回知识库直答，页面不会空手而归
	if resp.StatusCode >= 400 && m.Kind == "expert" && m.KB != "" {
		answer := composeKBAnswer(kbQuery, kbHits)
		_, _ = db.ExecContext(ctx,
			`INSERT INTO api_calls(created_at, api_key_id, key_name, model, status_code, latency_ms, error)
			 VALUES(?, ?, ?, ?, 200, ?, 'kb_fallback_upstream')`, now, k.ID, k.Name, k.Model, elapsed)
		writeOpenChatAnswer(w, m, answer, kbHits)
		return
	}
	errNote := ""
	if resp.StatusCode >= 400 {
		errNote = truncate(string(respBytes), 200)
	}
	_, _ = db.ExecContext(ctx,
		`INSERT INTO api_calls(created_at, api_key_id, key_name, model, status_code, latency_ms, error)
		 VALUES(?, ?, ?, ?, ?, ?, ?)`, now, k.ID, k.Name, k.Model, resp.StatusCode, elapsed, errNote)

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		price, _ := strconv.ParseInt(getSetting(ctx, db, "unit_price_milli", "67"), 10, 64)
		_, _ = db.ExecContext(ctx,
			`UPDATE api_keys SET quota_used = quota_used + 1, calls_used = calls_used + 1,
			   earned_milli = earned_milli + ?, last_called_at = ? WHERE id = ?`,
			price, now, k.ID)
		_, _ = db.ExecContext(ctx,
			`INSERT INTO earnings(created_at, api_key_id, calls, amount_milli, source) VALUES(?, ?, 1, ?, 'open-gateway')`,
			now, k.ID, price)
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/json; charset=utf-8"
	}
	status := resp.StatusCode
	if status >= 500 {
		// 边缘代理会把 5xx 转成自身错误页，用 424 明确表达“上游失败”并保留上游原文
		status = http.StatusFailedDependency
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-DevAgent-Model", k.Model)
	w.Header().Set("X-DevAgent-Quota-Mode", k.QuotaMode)
	w.Header().Set("X-DevAgent-Upstream-Status", strconv.Itoa(resp.StatusCode))
	w.WriteHeader(status)
	_, _ = w.Write(respBytes)
}

// ---------- 排队取答（不依赖任何隧道） ----------

// askBroQueue 把问题写进 bridge_jobs，等本机 bro_agent.py 生成后回填。
func askBroQueue(ctx context.Context, db *sql.DB, m *modelRow, body []byte, wait time.Duration) (string, bool) {
	now := time.Now().Unix()
	res, err := db.ExecContext(ctx,
		`INSERT INTO bridge_jobs(created_at, status, model, request_body) VALUES(?, 'pending', ?, ?)`,
		now, m.ID, string(body))
	if err != nil {
		return "", false
	}
	id, _ := res.LastInsertId()
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return "", false
		case <-time.After(350 * time.Millisecond):
		}
		var status, answer string
		if err := db.QueryRowContext(ctx,
			`SELECT status, COALESCE(answer,'') FROM bridge_jobs WHERE id = ?`, id).Scan(&status, &answer); err != nil {
			continue
		}
		if status == "done" && strings.TrimSpace(answer) != "" {
			return answer, true
		}
		if status == "error" || status == "expired" {
			return "", false
		}
	}
	_, _ = db.ExecContext(context.Background(),
		`UPDATE bridge_jobs SET status='expired', finished_at=? WHERE id=? AND status IN ('pending','running')`, time.Now().Unix(), id)
	return "", false
}

func bridgeKeyOK(r *http.Request) bool {
	params, err := function.ReadConfig()
	if err != nil {
		return false
	}
	want, _ := params.Get("BRIDGE_TOKEN")
	if want == "" {
		return false
	}
	got := r.Header.Get("X-Bridge-Key")
	if got == "" {
		got = r.URL.Query().Get("k")
	}
	return got == want
}

// handleBridgePull 本机 agent 长轮询取任务：最多挂 20 秒，没有任务返回 {job:null}。
func handleBridgePull(w http.ResponseWriter, r *http.Request) {
	openCORS(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !bridgeKeyOK(r) {
		writeOpenError(w, http.StatusUnauthorized, "unauthorized", "bridge key 无效")
		return
	}
	ctx := r.Context()
	db, err := openDB(ctx)
	if err != nil {
		writeOpenError(w, http.StatusServiceUnavailable, "db_unavailable", err.Error())
		return
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		var id int64
		var body string
		err := db.QueryRowContext(ctx,
			`SELECT id, request_body FROM bridge_jobs WHERE status='pending' ORDER BY id ASC LIMIT 1`).Scan(&id, &body)
		if err == nil {
			res, uerr := db.ExecContext(ctx,
				`UPDATE bridge_jobs SET status='running', claimed_at=? WHERE id=? AND status='pending'`, time.Now().Unix(), id)
			if uerr == nil {
				if n, _ := res.RowsAffected(); n == 1 {
					writeJSON(w, http.StatusOK, map[string]any{"job": map[string]any{"id": id, "body": body}})
					return
				}
			}
			continue
		}
		if time.Now().After(deadline) {
			writeJSON(w, http.StatusOK, map[string]any{"job": nil})
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// handleBridgeDone 本机 agent 回填答案。
func handleBridgeDone(w http.ResponseWriter, r *http.Request) {
	openCORS(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !bridgeKeyOK(r) {
		writeOpenError(w, http.StatusUnauthorized, "unauthorized", "bridge key 无效")
		return
	}
	ctx := r.Context()
	var body struct {
		ID     int64  `json:"id"`
		Answer string `json:"answer"`
		Error  string `json:"error"`
	}
	if err := decodeBody(r, &body); err != nil || body.ID == 0 {
		writeOpenError(w, http.StatusBadRequest, "bad_request", "需要 id 与 answer")
		return
	}
	db, err := openDB(ctx)
	if err != nil {
		writeOpenError(w, http.StatusServiceUnavailable, "db_unavailable", err.Error())
		return
	}
	status := "done"
	if strings.TrimSpace(body.Answer) == "" {
		status = "error"
	}
	_, _ = db.ExecContext(ctx,
		`UPDATE bridge_jobs SET status=?, answer=?, error=?, finished_at=? WHERE id=?`,
		status, body.Answer, truncate(body.Error, 300), time.Now().Unix(), body.ID)
	// 顺手清掉 1 小时前的旧任务，避免表越积越大
	_, _ = db.ExecContext(ctx, `DELETE FROM bridge_jobs WHERE created_at < ?`, time.Now().Add(-time.Hour).Unix())
	writeJSON(w, http.StatusOK, map[string]any{"result": "ok"})
}

// ---------- 收费闭环：下单 → 作者确认 → 自动发卡 ----------

func reportKeyOK(r *http.Request) bool {
	params, err := function.ReadConfig()
	if err != nil {
		return false
	}
	want, _ := params.Get("REPORT_KEY")
	got := r.Header.Get("X-Report-Key")
	if got == "" {
		got = r.URL.Query().Get("k")
	}
	return want != "" && got == want
}

// handleOpenOrder 用户提交购买意向（不收款，只登记）。
func handleOpenOrder(w http.ResponseWriter, r *http.Request) {
	openCORS(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		writeOpenError(w, http.StatusMethodNotAllowed, "method_not_allowed", "仅支持 POST")
		return
	}
	ctx := r.Context()
	var body struct {
		Plan    string `json:"plan"`
		Contact string `json:"contact"`
		Note    string `json:"note"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeOpenError(w, http.StatusBadRequest, "bad_request", "请求体无效")
		return
	}
	body.Contact = strings.TrimSpace(body.Contact)
	if body.Contact == "" || len(body.Contact) > 120 {
		writeOpenError(w, http.StatusBadRequest, "bad_request", "请填写联系方式（微信 / 邮箱 / QQ）")
		return
	}
	plan := strings.TrimSpace(body.Plan)
	if plan == "" {
		plan = "monthly"
	}
	if plan != "monthly" && plan != "percall" && plan != "enterprise" {
		writeOpenError(w, http.StatusBadRequest, "bad_request", "套餐只能是 monthly / percall / enterprise")
		return
	}
	db, err := openDB(ctx)
	if err != nil {
		writeOpenError(w, http.StatusInternalServerError, "backend_error", "数据库不可用")
		return
	}
	now := time.Now()
	orderNo := "ORD" + now.Format("0102") + strconv.Itoa(int(now.Unix()%100000))
	if _, err := db.ExecContext(ctx,
		`INSERT INTO orders(order_no, created_at, plan, contact, note, status) VALUES(?, ?, ?, ?, ?, 'pending')`,
		orderNo, now.Unix(), plan, body.Contact, truncate(strings.TrimSpace(body.Note), 300)); err != nil {
		writeOpenError(w, http.StatusInternalServerError, "backend_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": "ok", "order_no": orderNo})
}

// handleOpenAdminOrder 作者侧订单管理：list / approve（自动发卡）/ reject。
func handleOpenAdminOrder(w http.ResponseWriter, r *http.Request) {
	openCORS(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !reportKeyOK(r) {
		writeOpenError(w, http.StatusForbidden, "forbidden", "缺少有效的运维凭据")
		return
	}
	ctx := r.Context()
	db, err := openDB(ctx)
	if err != nil {
		writeOpenError(w, http.StatusInternalServerError, "backend_error", "数据库不可用")
		return
	}
	action := r.URL.Query().Get("action")
	var body struct {
		Action     string `json:"action"`
		ID         int64  `json:"id"`
		QuotaMode  string `json:"quota_mode"`
		QuotaLimit int    `json:"quota_limit"`
		Note       string `json:"note"`
	}
	if r.Method == http.MethodPost {
		_ = decodeBody(r, &body)
	}
	if action == "" {
		action = body.Action
	}
	if action == "" {
		action = "list"
	}
	if action == "list" {
		rows, err := db.QueryContext(ctx,
			`SELECT id, order_no, created_at, plan, contact, note, status, api_key, handled_at
			 FROM orders ORDER BY id DESC LIMIT 50`)
		if err != nil {
			writeOpenError(w, http.StatusInternalServerError, "backend_error", err.Error())
			return
		}
		defer rows.Close()
		out := []map[string]any{}
		for rows.Next() {
			var id, created, handled int64
			var orderNo, plan, contact, note, status, apiKey string
			if rows.Scan(&id, &orderNo, &created, &plan, &contact, &note, &status, &apiKey, &handled) == nil {
				masked := ""
				if len(apiKey) > 8 {
					masked = apiKey[:8] + "…" + apiKey[len(apiKey)-4:]
				}
				out = append(out, map[string]any{"id": id, "order_no": orderNo, "created_at": created,
					"plan": plan, "contact": contact, "note": note, "status": status,
					"api_key": masked, "handled_at": handled})
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"orders": out})
		return
	}
	if action == "reject" {
		if _, err := db.ExecContext(ctx, `UPDATE orders SET status='rejected', handled_at=? WHERE id=? AND status='pending'`,
			time.Now().Unix(), body.ID); err != nil {
			writeOpenError(w, http.StatusInternalServerError, "backend_error", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"result": "ok"})
		return
	}
	if action != "approve" {
		writeOpenError(w, http.StatusBadRequest, "bad_request", "action 只能是 list / approve / reject")
		return
	}
	var orderNo, plan, contact, status string
	if err := db.QueryRowContext(ctx, `SELECT order_no, plan, contact, status FROM orders WHERE id=?`, body.ID).
		Scan(&orderNo, &plan, &contact, &status); err != nil {
		writeOpenError(w, http.StatusNotFound, "not_found", "订单不存在")
		return
	}
	if status != "pending" {
		writeOpenError(w, http.StatusConflict, "conflict", "订单已处理："+status)
		return
	}
	mode, limit := body.QuotaMode, body.QuotaLimit
	if mode == "" {
		if plan == "percall" {
			mode, limit = "daily", 500
		} else {
			mode, limit = "unlimited", 1000000
		}
	}
	mode, limit, nerr := normalizeQuota(mode, limit)
	if nerr != nil {
		writeOpenError(w, http.StatusBadRequest, "bad_request", nerr.Error())
		return
	}
	key, kerr := newKey()
	if kerr != nil {
		writeOpenError(w, http.StatusInternalServerError, "backend_error", "生成密钥失败")
		return
	}
	legacy := limit
	if mode == "unlimited" {
		legacy = 0
	}
	now := time.Now().Unix()
	note := truncate("订单 "+orderNo+" 联系人 "+contact, 200)
	if _, ierr := db.ExecContext(ctx,
		`INSERT INTO api_keys(name, api_key, daily_quota, plan, status, created_at, note,
		    model, quota_mode, quota_limit, quota_used, quota_reset_at)
		 VALUES(?, ?, ?, ?, 'active', ?, ?, 'multiplex', ?, ?, 0, 0)`,
		"ord-"+orderNo, key, legacy, "pro", now, note, mode, limit); ierr != nil {
		writeOpenError(w, http.StatusInternalServerError, "backend_error", ierr.Error())
		return
	}
	_, _ = db.ExecContext(ctx, `UPDATE orders SET status='approved', api_key=?, handled_at=? WHERE id=?`,
		key, now, body.ID)
	writeJSON(w, http.StatusOK, map[string]any{"result": "ok", "api_key": key, "order_no": orderNo,
		"contact": contact, "quota_mode": mode, "quota_limit": limit, "model": "multiplex"})
}

// handleOpenStats 每日经营巡检：仅凭 REPORT_KEY 可读，返回调用量、收入、订单。
// handleOpenAdminModel 运维修改模型的展示名/备注（X-Report-Key 鉴权）。
func handleOpenAdminModel(w http.ResponseWriter, r *http.Request) {
	openCORS(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		writeOpenError(w, http.StatusMethodNotAllowed, "method_not_allowed", "仅支持 POST")
		return
	}
	if !reportKeyOK(r) {
		writeOpenError(w, http.StatusForbidden, "forbidden", "缺少有效的运维凭据")
		return
	}
	ctx := r.Context()
	db, err := openDB(ctx)
	if err != nil {
		writeOpenError(w, http.StatusInternalServerError, "backend_error", "数据库不可用")
		return
	}
	var body struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Note string `json:"note"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeOpenError(w, http.StatusBadRequest, "bad_request", "请求体无效")
		return
	}
	id := strings.TrimSpace(body.ID)
	if id == "" {
		writeOpenError(w, http.StatusBadRequest, "bad_request", "缺少模型 id")
		return
	}
	var curName, curNote string
	if err := db.QueryRowContext(ctx, `SELECT name, COALESCE(note,'') FROM models WHERE id = ?`, id).Scan(&curName, &curNote); err != nil {
		writeOpenError(w, http.StatusNotFound, "not_found", "模型不存在："+id)
		return
	}
	name, note := curName, curNote
	if v := strings.TrimSpace(body.Name); v != "" {
		name = v
	}
	if v := strings.TrimSpace(body.Note); v != "" {
		note = v
	}
	if _, err := db.ExecContext(ctx, `UPDATE models SET name = ?, note = ? WHERE id = ?`, name, note, id); err != nil {
		writeOpenError(w, http.StatusInternalServerError, "backend_error", "更新模型失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": "ok", "model": map[string]string{"id": id, "name": name, "note": note}})
}

func handleOpenStats(w http.ResponseWriter, r *http.Request) {
	openCORS(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !reportKeyOK(r) {
		writeOpenError(w, http.StatusForbidden, "forbidden", "缺少有效的运维凭据")
		return
	}
	ctx := r.Context()
	db, err := openDB(ctx)
	if err != nil {
		writeOpenError(w, http.StatusInternalServerError, "backend_error", "数据库不可用")
		return
	}
	const cst = 8 * 3600
	now := time.Now().Unix()
	dayStart := ((now+cst)/86400)*86400 - cst
	out := map[string]any{"date": time.Unix(dayStart+cst, 0).UTC().Format("2006-01-02"), "generated_at": now}
	// 总密钥
	var totalKeys, activeKeys, paidKeys int
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(CASE WHEN status='active' THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN status='active' AND plan NOT IN ('free','bro-free','') THEN 1 ELSE 0 END),0) FROM api_keys`).
		Scan(&totalKeys, &activeKeys, &paidKeys)
	out["keys"] = map[string]any{"total": totalKeys, "active": activeKeys, "paid_active": paidKeys}
	// 今日调用
	var todayCalls, todayKeys int
	var todayEarned int64
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(DISTINCT key_name), COALESCE(SUM(CASE WHEN status_code=200 THEN 1 ELSE 0 END),0)
		FROM api_calls WHERE created_at >= ?`, dayStart).Scan(&todayCalls, &todayKeys, &todayEarned)
	out["today"] = map[string]any{"calls": todayCalls, "distinct_keys": todayKeys, "ok_calls": todayEarned}
	// 今日计费（earned_milli 是累计值；今日口径用 api_calls 记录 + 密钥当日 used）
	var todayQuotaUsed int
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(SUM(quota_used),0) FROM api_keys WHERE quota_reset_at >= ?`, dayStart).Scan(&todayQuotaUsed)
	var totalEarned int64
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(SUM(earned_milli),0) FROM api_keys`).Scan(&totalEarned)
	unit, _ := strconv.ParseInt(getSetting(ctx, db, "unit_price_milli", "67"), 10, 64)
	out["revenue"] = map[string]any{"today_quota_used": todayQuotaUsed, "unit_price_milli": unit,
		"today_quota_value_milli": int64(todayQuotaUsed) * unit, "total_earned_milli": totalEarned}
	// 近 7 天逐日
	days := []map[string]any{}
	for i := 6; i >= 0; i-- {
		s := dayStart - int64(i)*86400
		e := s + 86400
		var c, ok int
		_ = db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(CASE WHEN status_code=200 THEN 1 ELSE 0 END),0)
			FROM api_calls WHERE created_at >= ? AND created_at < ?`, s, e).Scan(&c, &ok)
		var q int
		_ = db.QueryRowContext(ctx, `SELECT COALESCE(SUM(quota_used),0) FROM api_keys WHERE quota_reset_at >= ? AND quota_reset_at < ?`, s, e).Scan(&q)
		days = append(days, map[string]any{"date": time.Unix(s+cst, 0).UTC().Format("2006-01-02"), "calls": c, "ok_calls": ok, "quota_used": q})
	}
	out["last7"] = days
	// 订单
	var pending, approved, rejected int
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(SUM(CASE WHEN status='pending' THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN status='approved' THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN status='rejected' THEN 1 ELSE 0 END),0) FROM orders`).
		Scan(&pending, &approved, &rejected)
	out["orders"] = map[string]any{"pending": pending, "approved": approved, "rejected": rejected}
	// 免费密钥余量
	var freeUsed, freeLimit int
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(SUM(quota_used),0), COALESCE(SUM(quota_limit),0) FROM api_keys
		WHERE status='active' AND plan IN ('free','bro-free','')`).Scan(&freeUsed, &freeLimit)
	out["free"] = map[string]any{"used": freeUsed, "limit_sum": freeLimit}
	writeJSON(w, http.StatusOK, out)
}

// handleOpenAdminKey 运维用：按 REPORT_KEY 调整某把密钥的额度/状态（不下发密钥明文）。
func handleOpenAdminKey(w http.ResponseWriter, r *http.Request) {
	openCORS(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		writeOpenError(w, http.StatusMethodNotAllowed, "method_not_allowed", "仅支持 POST")
		return
	}
	ctx := r.Context()
	params, _ := function.ReadConfig()
	want, _ := params.Get("REPORT_KEY")
	got := r.Header.Get("X-Report-Key")
	if got == "" {
		got = r.URL.Query().Get("k")
	}
	if want == "" || got != want {
		writeOpenError(w, http.StatusForbidden, "forbidden", "缺少有效的运维凭据")
		return
	}
	db, err := openDB(ctx)
	if err != nil {
		writeOpenError(w, http.StatusInternalServerError, "backend_error", "数据库不可用")
		return
	}
	var body struct {
		APIKey     string `json:"api_key"`
		ID         string `json:"id"`
		QuotaMode  string `json:"quota_mode"`
		QuotaLimit int    `json:"quota_limit"`
		Status     string `json:"status"`
		Plan       string `json:"plan"`
		Create     bool   `json:"create"`
		Name       string `json:"name"`
		Model      string `json:"model"`
		Note       string `json:"note"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeOpenError(w, http.StatusBadRequest, "bad_request", "请求体无效")
		return
	}
	// 新建密钥（运维用）
	if body.Create {
		name := strings.TrimSpace(body.Name)
		modelID := strings.TrimSpace(body.Model)
		if name == "" || modelID == "" {
			writeOpenError(w, http.StatusBadRequest, "bad_request", "create 需要 name 与 model")
			return
		}
		if _, gerr := getModel(ctx, db, modelID); gerr != nil {
			writeOpenError(w, http.StatusBadRequest, "model_unavailable", "模型不存在："+modelID)
			return
		}
		mode, limit, nerr := normalizeQuota(body.QuotaMode, body.QuotaLimit)
		if nerr != nil {
			writeOpenError(w, http.StatusBadRequest, "bad_request", nerr.Error())
			return
		}
		key, kerr := newKey()
		if kerr != nil {
			writeOpenError(w, http.StatusInternalServerError, "backend_error", "生成密钥失败")
			return
		}
		legacy := limit
		if mode == "unlimited" {
			legacy = 0
		}
		plan := body.Plan
		if plan == "" {
			plan = "bro-free"
		}
		if _, ierr := db.ExecContext(ctx,
			`INSERT INTO api_keys(name, api_key, daily_quota, plan, status, created_at, note,
			    model, quota_mode, quota_limit, quota_used, quota_reset_at)
			 VALUES(?, ?, ?, ?, 'active', ?, ?, ?, ?, ?, 0, 0)`,
			name, key, legacy, plan, time.Now().Unix(), body.Note, modelID, mode, limit); ierr != nil {
			writeOpenError(w, http.StatusInternalServerError, "backend_error", ierr.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"result": "ok", "api_key": key,
			"name": name, "model": modelID, "quota_mode": mode, "quota_limit": limit})
		return
	}
	if body.APIKey == "" && body.ID == "" {
		writeOpenError(w, http.StatusBadRequest, "bad_request", "需要 api_key、id 或 create")
		return
	}
	where, arg := "api_key = ?", body.APIKey
	if body.APIKey == "" {
		where, arg = "id = ?", body.ID
	}
	sets := []string{}
	args := []any{}
	if body.QuotaMode != "" {
		mode, limit, nerr := normalizeQuota(body.QuotaMode, body.QuotaLimit)
		if nerr != nil {
			writeOpenError(w, http.StatusBadRequest, "bad_request", nerr.Error())
			return
		}
		sets = append(sets, "quota_mode = ?", "quota_limit = ?", "quota_used = 0", "quota_reset_at = ?")
		args = append(args, mode, limit, time.Now().Unix())
	}
	if body.Status != "" {
		sets = append(sets, "status = ?")
		args = append(args, body.Status)
	}
	if body.Plan != "" {
		sets = append(sets, "plan = ?")
		args = append(args, body.Plan)
	}
	if len(sets) == 0 {
		writeOpenError(w, http.StatusBadRequest, "bad_request", "没有要修改的字段")
		return
	}
	q := "UPDATE api_keys SET " + strings.Join(sets, ", ") + " WHERE " + where
	args = append(args, arg)
	if _, err := db.ExecContext(ctx, q, args...); err != nil {
		writeOpenError(w, http.StatusInternalServerError, "backend_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": "ok"})
}

// ---------- 自检 ----------

// handleOpenDiag 用于运维自检：仅凭 REPORT_KEY 可读，不下发任何密钥与语料内容。
func handleOpenDiag(w http.ResponseWriter, r *http.Request) {
	openCORS(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	ctx := r.Context()
	params, _ := function.ReadConfig()
	want, _ := params.Get("REPORT_KEY")
	got := r.URL.Query().Get("k")
	if got == "" {
		got = r.Header.Get("X-Report-Key")
	}
	if want == "" || got != want {
		writeOpenError(w, http.StatusForbidden, "forbidden", "缺少有效的自检凭据")
		return
	}
	out := map[string]any{}
	paramOwner, _ := params.Get("OWNER_PRINCIPAL_ID")
	out["param_owner"] = paramOwner
	out["web_ids"] = webIDs()
	db, err := openDB(ctx)
	if err != nil {
		out["db_ok"] = false
		out["db_error"] = err.Error()
		writeJSON(w, http.StatusOK, out)
		return
	}
	out["db_ok"] = true
	out["settings_owner"] = getSetting(ctx, db, "owner_principal", "")
	out["effective_owner"] = expectedOwner(ctx, db)
	list, err := loadModels(ctx, db)
	if err != nil {
		out["models_error"] = err.Error()
		writeJSON(w, http.StatusOK, out)
		return
	}
	kinds := map[string]int{}
	items := make([]map[string]string, 0, len(list))
	for _, m := range list {
		kinds[m.Kind]++
		items = append(items, map[string]string{"id": m.ID, "kind": m.Kind, "kb": m.KB, "status": m.Status})
	}
	out["models_total"] = len(list)
	out["models_kinds"] = kinds
	out["models"] = items
	if as := r.URL.Query().Get("as"); as != "" {
		out["checked_principal"] = as
		out["would_be_owner"] = as == expectedOwner(ctx, db)
	}
	writeJSON(w, http.StatusOK, out)
}

func handleOpenModels(w http.ResponseWriter, r *http.Request) {
	openCORS(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	ctx := r.Context()
	db, err := openDB(ctx)
	if err != nil {
		writeOpenError(w, http.StatusInternalServerError, "backend_error", "数据库不可用")
		return
	}
	token := bearerToken(r)
	k, err := resolveOpenKey(ctx, db, token)
	if err != nil {
		writeOpenError(w, http.StatusUnauthorized, "invalid_key", "密钥无效")
		return
	}
	if k.Status != "active" {
		writeOpenError(w, http.StatusForbidden, "key_disabled", "该密钥已被封禁或停用")
		return
	}
	m, err := getModel(ctx, db, k.Model)
	remaining := any("unlimited")
	if k.QuotaMode != "unlimited" {
		left := k.QuotaLimit - k.QuotaUsed
		if left < 0 {
			left = 0
		}
		remaining = left
	}
	out := map[string]any{
		"key_name":        k.Name,
		"quota_mode":      k.QuotaMode,
		"quota_limit":     k.QuotaLimit,
		"quota_used":      k.QuotaUsed,
		"quota_remaining": remaining,
		"model":           k.Model,
	}
	if err == nil {
		out["model_info"] = m
	}
	writeJSON(w, http.StatusOK, out)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// ---------- 路由 ----------

func main() {
	apiMux := http.NewServeMux()
	apiMux.HandleFunc("/api/me", ownerOnly(handleMe))
	apiMux.HandleFunc("/api/overview", ownerOnly(handleOverview))
	apiMux.HandleFunc("/api/models", ownerOnly(handleModels))
	apiMux.HandleFunc("/api/models/", ownerOnly(handleModelDelete))
	apiMux.HandleFunc("/api/calls", ownerOnly(handleCalls))
	apiMux.HandleFunc("/api/keys", ownerOnly(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			listKeys(w, r)
			return
		}
		createKey(w, r)
	}))
	apiMux.HandleFunc("/api/keys/", ownerOnly(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/ban"):
			banKey(w, r)
		case strings.HasSuffix(r.URL.Path, "/unban"):
			setKeyStatus(w, r, false)
		case strings.HasSuffix(r.URL.Path, "/reset"):
			resetKeyQuota(w, r)
		case r.Method == http.MethodPatch, r.Method == http.MethodPost:
			updateKey(w, r)
		default:
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "路由不存在"})
		}
	}))
	apiMux.HandleFunc("/api/violations", ownerOnly(handleViolations))
	apiMux.HandleFunc("/api/violations/", ownerOnly(handleViolationDecision))
	apiMux.HandleFunc("/api/settings", ownerOnly(handleSettings))
	apiMux.HandleFunc("/api/earnings", ownerOnly(handleEarnings))
	apiMux.HandleFunc("/api/earnings/claim", ownerOnly(handleClaim))

	internalMux := http.NewServeMux()
	internalMux.HandleFunc("/internal/report", handleInternalReport)
	internalMux.HandleFunc("/internal/usage", handleInternalUsage)

	openMux := http.NewServeMux()
	openMux.HandleFunc("/open/v1/chat", handleOpenChat)
	openMux.HandleFunc("/open/v1/chat/completions", handleOpenChat)
	openMux.HandleFunc("/open/v1/models", handleOpenModels)
	openMux.HandleFunc("/open/diag", handleOpenDiag)
	openMux.HandleFunc("/open/admin/key", handleOpenAdminKey)
	openMux.HandleFunc("/open/admin/model", handleOpenAdminModel)
	openMux.HandleFunc("/open/order", handleOpenOrder)
	openMux.HandleFunc("/open/admin/order", handleOpenAdminOrder)
	openMux.HandleFunc("/open/stats", handleOpenStats)
	openMux.HandleFunc("/open/ask", handleOpenAsk)
	openMux.HandleFunc("/open/ask/result", handleOpenAskResult)
	openMux.HandleFunc("/open/bridge/pull", handleBridgePull)
	openMux.HandleFunc("/open/bridge/done", handleBridgeDone)
	openMux.HandleFunc("/open/health", func(w http.ResponseWriter, r *http.Request) {
		openCORS(w)
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.Handle("/internal/", internalMux)
	mux.Handle("/open/", openMux)

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		serveWithAuth(w, r, apiMux, webIDs())
	})

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	_ = http.ListenAndServe(":"+port, mux)
}

// ---------- 异步取答：提交问题拿 job id，再轮询结果，绕开网关 60 秒超时 ----------

func handleOpenAsk(w http.ResponseWriter, r *http.Request) {
	openCORS(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		writeOpenError(w, http.StatusMethodNotAllowed, "method_not_allowed", "仅支持 POST")
		return
	}
	ctx := r.Context()
	db, err := openDB(ctx)
	if err != nil {
		writeOpenError(w, http.StatusInternalServerError, "backend_error", "数据库不可用")
		return
	}
	token := bearerToken(r)
	if token == "" {
		writeOpenError(w, http.StatusUnauthorized, "missing_key", "缺少密钥")
		return
	}
	k, err := resolveOpenKey(ctx, db, token)
	if err != nil {
		writeOpenError(w, http.StatusUnauthorized, "invalid_key", "密钥无效")
		return
	}
	if k.Status != "active" {
		writeOpenError(w, http.StatusForbidden, "key_disabled", "该密钥已被封禁或停用")
		return
	}
	now := time.Now().Unix()
	used := k.QuotaUsed
	if k.QuotaMode == "daily" && dayStart(now) > dayStart(k.ResetAt) {
		used = 0
		_, _ = db.ExecContext(ctx, `UPDATE api_keys SET quota_used = 0, quota_reset_at = ? WHERE id = ?`, now, k.ID)
	}
	if k.QuotaMode != "unlimited" && used >= k.QuotaLimit {
		msg := "今日免费 " + strconv.FormatInt(k.QuotaLimit, 10) + " 次已用完，UTC 0 点自动重置。需要不间断使用请升级为付费密钥。"
		writeJSON(w, http.StatusPaymentRequired, map[string]any{"error": map[string]any{
			"code": "quota_exceeded", "message": msg, "quota_mode": k.QuotaMode,
			"quota_limit": k.QuotaLimit, "quota_used": used, "upgrade": true,
		}})
		return
	}
	bodyBytes, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil || len(bytes.TrimSpace(bodyBytes)) == 0 {
		writeOpenError(w, http.StatusBadRequest, "bad_request", "请求体为空")
		return
	}
	var payload map[string]any
	if err := json.Unmarshal(bodyBytes, &payload); err != nil {
		writeOpenError(w, http.StatusBadRequest, "bad_request", "请求体不是合法 JSON")
		return
	}
	mid := k.Model
	if mid == "" {
		mid = "devagentbro"
	}
	if mid == "multiplex" {
		want, _ := payload["model"].(string)
		if want == "" {
			want, _ = payload["route"].(string)
		}
		want = strings.TrimSpace(want)
		if want == "" || want == "multiplex" {
			writeOpenError(w, http.StatusBadRequest, "bad_request", "multiplex 需要在请求体 model 里指定要用的产品")
			return
		}
		mid = want
	}
	m, err := getModel(ctx, db, mid)
	if err != nil || m.Status != "active" {
		writeOpenError(w, http.StatusServiceUnavailable, "model_unavailable", "绑定的模型不可用")
		return
	}
	payload["model"] = mid
	mt := 480
	if v, ok := payload["max_tokens"].(float64); ok && int(v) > 0 && int(v) < mt {
		mt = int(v)
	}
	payload["max_tokens"] = mt
	if _, ok := payload["temperature"]; !ok {
		payload["temperature"] = 0.3
	}
	// 专家变体：异步队列同样先检索绑定知识库，把原文片段注入上下文再交给模型
	if m.Kind == "expert" && m.KB != "" {
		q := lastUserText(payload)
		hits, herr := searchKB(ctx, m.KB, q, 5)
		if herr != nil {
			writeOpenError(w, http.StatusServiceUnavailable, "kb_unavailable", "知识库暂不可用："+herr.Error())
			return
		}
		if len(hits) > 0 {
			if merged, ok := injectRAG(payload, buildContext(hits)); ok {
				var np map[string]any
				if json.Unmarshal(merged, &np) == nil {
					payload = np
				}
			}
		}
	}
	clean, _ := json.Marshal(payload)
	res, err := db.ExecContext(ctx,
		`INSERT INTO bridge_jobs(created_at, status, model, request_body) VALUES(?, 'pending', ?, ?)`,
		now, m.ID, string(clean))
	if err != nil {
		writeOpenError(w, http.StatusInternalServerError, "backend_error", "创建任务失败")
		return
	}
	id, _ := res.LastInsertId()
	_, _ = db.ExecContext(ctx, `DELETE FROM bridge_jobs WHERE created_at < ?`, time.Now().Add(-2*time.Hour).Unix())
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "status": "pending", "model": m.ID})
}

func handleOpenAskResult(w http.ResponseWriter, r *http.Request) {
	openCORS(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet {
		writeOpenError(w, http.StatusMethodNotAllowed, "method_not_allowed", "仅支持 GET")
		return
	}
	ctx := r.Context()
	db, err := openDB(ctx)
	if err != nil {
		writeOpenError(w, http.StatusInternalServerError, "backend_error", "数据库不可用")
		return
	}
	token := bearerToken(r)
	if token == "" {
		writeOpenError(w, http.StatusUnauthorized, "missing_key", "缺少密钥")
		return
	}
	k, err := resolveOpenKey(ctx, db, token)
	if err != nil {
		writeOpenError(w, http.StatusUnauthorized, "invalid_key", "密钥无效")
		return
	}
	if k.Status != "active" {
		writeOpenError(w, http.StatusForbidden, "key_disabled", "该密钥已被封禁或停用")
		return
	}
	id, _ := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	if id <= 0 {
		writeOpenError(w, http.StatusBadRequest, "bad_request", "缺少 id")
		return
	}
	var status, answer, errMsg, mID string
	err = db.QueryRowContext(ctx,
		`SELECT status, COALESCE(answer,''), COALESCE(error,''), model FROM bridge_jobs WHERE id = ?`, id).
		Scan(&status, &answer, &errMsg, &mID)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "status": "not_found", "message": "任务不存在或已过期，请重新提问"})
		return
	}
	if status == "pending" || status == "running" {
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "status": status})
		return
	}
	if status == "error" || status == "expired" {
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "status": "error", "message": "模型生成失败，请重试"})
		return
	}
	m, gerr := getModel(ctx, db, mID)
	if gerr != nil || m == nil {
		m = &modelRow{ID: mID}
	}
	if status == "done" {
		now := time.Now().Unix()
		used := k.QuotaUsed
		if k.QuotaMode == "daily" && dayStart(now) > dayStart(k.ResetAt) {
			used = 0
		}
		if k.QuotaMode != "unlimited" && used >= k.QuotaLimit {
			writeJSON(w, http.StatusPaymentRequired, map[string]any{"error": map[string]any{
				"code": "quota_exceeded", "message": "今日免费额度已用完，请升级为付费密钥。",
				"quota_mode": k.QuotaMode, "quota_limit": k.QuotaLimit, "quota_used": used, "upgrade": true,
			}})
			return
		}
		cres, _ := db.ExecContext(ctx, `UPDATE bridge_jobs SET status='delivered' WHERE id = ? AND status='done'`, id)
		if n, _ := cres.RowsAffected(); n == 1 {
			price, _ := strconv.ParseInt(getSetting(ctx, db, "unit_price_milli", "67"), 10, 64)
			_, _ = db.ExecContext(ctx,
				`UPDATE api_keys SET quota_used = quota_used + 1, calls_used = calls_used + 1,
				   earned_milli = earned_milli + ?, last_called_at = ? WHERE id = ?`, price, now, k.ID)
			_, _ = db.ExecContext(ctx,
				`INSERT INTO api_calls(created_at, api_key_id, key_name, model, status_code, latency_ms, error)
				 VALUES(?, ?, ?, ?, 200, 0, 'bridge_queue_async')`, now, k.ID, k.Name, m.ID)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id": id, "status": "done", "content": answer, "model": m.ID,
		"variant": m.KB, "variant_name": expertVariants[m.KB],
		"choices": []map[string]any{{
			"index": 0, "finish_reason": "stop",
			"message": map[string]string{"role": "assistant", "content": answer},
		}},
	})
}
