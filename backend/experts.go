package main

// 专家变体检索层：把导出的知识库语料包（ndjson.gz）载入内存做暴力匹配。
// 语料量级约 8000 片 / 7.6 MB，全量扫描一次在毫秒级，
// 不需要引入 FTS 引擎，也不依赖外部服务。

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"sync"
	"unicode"

	"github.com/tianacloud/sdk-go/files"
	"github.com/tianacloud/sdk-go/function"
)

const expertKBPath = "devagent-experts.ndjson.gz"

// 变体清单：id -> 展示名。新增变体时同步维护。
var expertVariants = map[string]string{
	"security": "网络安全专家",
	"ai":       "AI 与大模型专家",
	"code":     "编程专家",
	"geo":      "地理专家",
	"meteo":    "气象专家",
	"edu":      "教育专家",
	"stats":    "统计与数据分析专家",
	"eigenflux": "EigenFlux 知识库专家",
}

type kbChunk struct {
	Variant string `json:"v"`
	Text    string `json:"t"`
	Source  string `json:"s"`
	URL     string `json:"u"`
	License string `json:"l"`
	lower   string
}

type kbStore struct {
	mu     sync.Mutex
	tried  bool
	chunks []kbChunk
	counts map[string]int
	err    error
}

var expertKB = &kbStore{}

func loadKB(ctx context.Context) (*kbStore, error) {
	expertKB.mu.Lock()
	defer expertKB.mu.Unlock()
	if expertKB.tried {
		return expertKB, expertKB.err
	}
	expertKB.tried = true
	client := function.Files()
	resp, err := client.Get(ctx, expertKBPath, files.GetOptions{})
	if err != nil {
		expertKB.err = err
		return expertKB, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		expertKB.err = errors.New("知识库文件不可读，状态码 " + itoa(resp.StatusCode))
		return expertKB, expertKB.err
	}
	gz, err := gzip.NewReader(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		expertKB.err = err
		return expertKB, err
	}
	defer gz.Close()
	counts := map[string]int{}
	sc := bufio.NewScanner(gz)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<22)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var c kbChunk
		if json.Unmarshal(line, &c) != nil {
			continue
		}
		c.lower = strings.ToLower(c.Text)
		counts[c.Variant]++
		expertKB.chunks = append(expertKB.chunks, c)
	}
	if err := sc.Err(); err != nil {
		expertKB.err = err
		return expertKB, err
	}
	expertKB.counts = counts
	return expertKB, nil
}

func itoa(n int) string {
	return strconv.Itoa(n)
}

// tokens 把问题拆成检索词：英文按整词，中文按二元组（单字太容易命中噪声）。
func tokens(q string) []string {
	var out []string
	seen := map[string]bool{}
	push := func(t string) {
		if t == "" || seen[t] {
			return
		}
		seen[t] = true
		out = append(out, t)
	}
	var word []rune
	var cjk []rune
	flushWord := func() {
		if len(word) >= 2 {
			push(strings.ToLower(string(word)))
		}
		word = word[:0]
	}
	flushCJK := func() {
		if len(cjk) == 1 {
			push(string(cjk))
		}
		for i := 0; i+1 < len(cjk); i++ {
			push(string(cjk[i : i+2]))
		}
		cjk = cjk[:0]
	}
	for _, r := range q {
		switch {
		case unicode.Is(unicode.Han, r):
			flushWord()
			cjk = append(cjk, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			flushCJK()
			word = append(word, r)
		default:
			flushWord()
			flushCJK()
		}
	}
	flushWord()
	flushCJK()
	if len(out) > 16 {
		out = out[:16]
	}
	return out
}

type kbHit struct {
	Text    string  `json:"text"`
	Source  string  `json:"source"`
	URL     string  `json:"url"`
	License string  `json:"license"`
	Score   float64 `json:"score"`
}

// searchKB 在指定变体内检索，返回 top-k。中文按二元组计分，英文按整词计分。
func searchKB(ctx context.Context, variant, query string, k int) ([]kbHit, error) {
	store, err := loadKB(ctx)
	if err != nil {
		return nil, err
	}
	if k <= 0 || k > 8 {
		k = 5
	}
	type weighted struct {
		term string
		w    float64
	}
	orig := tokens(query)
	// 原词权重 1.0；中英映射来的扩展词权重 0.45，避免"气候"这类泛词压过真正命中的术语
	terms := make([]weighted, 0, len(orig)*2)
	seen := map[string]bool{}
	for _, t := range orig {
		if seen[t] {
			continue
		}
		seen[t] = true
		terms = append(terms, weighted{t, 1.0})
	}
	for _, t := range expandQuery(query) {
		if seen[t] {
			continue
		}
		seen[t] = true
		terms = append(terms, weighted{t, 0.7})
	}
	if len(terms) == 0 {
		return []kbHit{}, nil
	}
	hits := []kbHit{}
	for i := range store.chunks {
		c := &store.chunks[i]
		if c.Variant != variant {
			continue
		}
		score := 0.0
		covered := 0
		for _, tw := range terms {
			n := strings.Count(c.lower, tw.term)
			if n == 0 {
				continue
			}
			if n > 3 {
				n = 3
			}
			score += float64(n) * tw.w
			if tw.w >= 1.0 {
				covered++
			}
		}
		if score == 0 {
			continue
		}
		// 原词覆盖率：问题里的词命中得越多越相关
		if len(orig) > 0 {
			score += 3.0 * float64(covered) / float64(len(orig))
		}
		chapter := strings.ToLower(c.Source + " " + c.URL)
		for _, t := range orig {
			if strings.Contains(chapter, t) {
				score += 1.5
			}
		}
		for _, t := range expandQuery(query) {
			if strings.Contains(chapter, t) {
				score += 1.6 // 章节名命中是最强信号，尤其对跨语言检索
			}
		}
		// 习题卷、附录、索引这类页面会抢走定义类问题的位置，降权
		for _, junk := range []string{"practice", "exercise", "homework", "appendix",
			"glossary", "front_matter", "back_matter", "index%3a"} {
			if strings.Contains(chapter, junk) {
				score -= 1.2
			}
		}
		hits = append(hits, kbHit{Text: c.Text, Source: c.Source, URL: c.URL, License: c.License, Score: score})
	}
	sort.SliceStable(hits, func(a, b int) bool { return hits[a].Score > hits[b].Score })
	if len(hits) > k {
		hits = hits[:k]
	}
	return hits, nil
}

// buildContext 把检索结果拼成给模型的参考资料块。
func buildContext(hits []kbHit) string {
	var b strings.Builder
	b.WriteString("下面是可能与用户问题相关的若干资料片段，仅供参考；请自行判断是否对题，对题就用它的事实作答，不对题就按常识如实回答，资料不足时明说，不要编造。")
	b.WriteString("回答要求：先给结论，再用简洁的依据说明；直接说内容本身，不要复述这些片段，也不要出现“根据知识库”“检索到的权威资料”“原文摘录”“未经过生成模型改写”之类的套话。\n\n")
	for i, h := range hits {
		b.WriteString("【资料")
		b.WriteString(itoa(i + 1))
		b.WriteString("】")
		b.WriteString(h.Source)
		if h.URL != "" {
			b.WriteString("（")
			b.WriteString(h.URL)
			b.WriteString("）")
		}
		b.WriteString("\n")
		b.WriteString(h.Text)
		b.WriteString("\n\n")
	}
	return b.String()
}

// lastUserText 取最后一条用户消息的文本，兼容 content 为字符串或富文本数组。
func lastUserText(payload map[string]any) string {
	if payload == nil {
		return ""
	}
	msgs, ok := payload["messages"].([]any)
	if !ok {
		return ""
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		m, ok := msgs[i].(map[string]any)
		if !ok {
			continue
		}
		if role, _ := m["role"].(string); role != "" && role != "user" {
			continue
		}
		switch c := m["content"].(type) {
		case string:
			if strings.TrimSpace(c) != "" {
				return c
			}
		case []any:
			var b strings.Builder
			for _, part := range c {
				if pm, ok := part.(map[string]any); ok {
					if t, ok := pm["text"].(string); ok {
						b.WriteString(t)
						b.WriteString("\n")
					}
				}
			}
			if strings.TrimSpace(b.String()) != "" {
				return b.String()
			}
		}
	}
	return ""
}

func isRetrieveOnly(payload map[string]any) bool {
	if payload == nil {
		return false
	}
	if v, ok := payload["retrieve_only"].(bool); ok && v {
		return true
	}
	if v, ok := payload["retrieve_only"].(string); ok && (v == "1" || strings.EqualFold(v, "true")) {
		return true
	}
	return false
}

// injectRAG 把参考资料作为 system 消息插到最前；没有 messages 时退化为 rag_context 字段。
func injectRAG(payload map[string]any, context string) ([]byte, bool) {
	if payload == nil {
		return nil, false
	}
	sys := map[string]any{
		"role":    "system",
		"content": "你是该领域的专家助手。" + context,
	}
	if msgs, ok := payload["messages"].([]any); ok {
		newMsgs := make([]any, 0, len(msgs)+1)
		newMsgs = append(newMsgs, sys)
		newMsgs = append(newMsgs, msgs...)
		payload["messages"] = newMsgs
	} else {
		payload["rag_context"] = context
	}
	delete(payload, "retrieve_only")
	out, err := json.Marshal(payload)
	if err != nil {
		return nil, false
	}
	return out, true
}

// zh2en 中英术语映射：中文提问去查英文语料时，靠它把问题落到教材用词上。
// 规模有限，只覆盖高频学科词；目的是让英文开放教材对中文提问可用。
var zh2en = map[string][]string{
	"季风": {"monsoon"}, "信风": {"trade winds"}, "气旋": {"cyclone"}, "反气旋": {"anticyclone"},
	"降水": {"precipitation", "rainfall"}, "气候": {"climate"}, "气温": {"temperature"},
	"海拔": {"elevation", "altitude"}, "地形": {"topography", "landform"}, "地貌": {"landform", "geomorphology"},
	"风化": {"weathering"}, "侵蚀": {"erosion"}, "沉积": {"deposition", "sediment"},
	"板块": {"plate", "tectonic"}, "地震": {"earthquake"}, "火山": {"volcano"},
	"土壤": {"soil"}, "河流": {"river", "stream"}, "冰川": {"glacier"}, "沙漠": {"desert"},
	"洋流": {"ocean current"}, "纬度": {"latitude"}, "经度": {"longitude"}, "时区": {"time zone"},
	"地图": {"map"}, "比例尺": {"scale"}, "投影": {"projection"}, "遥感": {"remote sensing"},
	"大气": {"atmosphere"}, "对流": {"convection"}, "锋面": {"front"}, "气压": {"pressure"},
	"湿度": {"humidity"}, "凝结": {"condensation"}, "蒸发": {"evaporation"}, "云": {"cloud"},
	"台风": {"typhoon", "hurricane"}, "雷暴": {"thunderstorm"}, "环流": {"circulation"},
	"辐射": {"radiation"}, "温室效应": {"greenhouse effect"}, "递减率": {"lapse rate"},
	"露点": {"dew point"}, "能见度": {"visibility"}, "观测": {"observation"}, "预报": {"forecast"},
	"假设检验": {"hypothesis testing"}, "显著性": {"significance"}, "概率": {"probability"},
	"样本": {"sample"}, "方差": {"variance"}, "标准差": {"standard deviation"},
	"回归": {"regression"}, "置信区间": {"confidence interval"}, "偏差": {"bias"},
	"注入": {"injection"}, "跨站脚本": {"cross-site scripting"}, "认证": {"authentication"},
	"授权": {"authorization"}, "加密": {"encryption"}, "漏洞": {"vulnerability"},
	"渗透测试": {"penetration testing"}, "会话": {"session"}, "凭据": {"credential"},
	"动机": {"motivation"}, "建构主义": {"constructivism"}, "评价": {"assessment"},
	"认知发展": {"cognitive development"}, "课堂管理": {"classroom management"},
	"教学设计": {"instructional design"}, "注意力": {"attention"},
	"神经网络": {"neural network"}, "梯度下降": {"gradient descent"},
	"过拟合": {"overfitting"}, "卷积": {"convolution"},
	"版本控制": {"version control"}, "分支": {"branch"}, "合并": {"merge"},
	"提交": {"commit"}, "指针": {"pointer"}, "递归": {"recursion"},
}

// en2zh 反方向：英文提问检索中文语料时使用。
var en2zh = map[string][]string{
	"monsoon": {"季风"}, "attention": {"注意力"}, "gradient descent": {"梯度下降"},
	"overfitting": {"过拟合"}, "convolution": {"卷积"}, "neural network": {"神经网络"},
	"commit": {"提交"}, "branch": {"分支"}, "merge": {"合并"}, "rebase": {"变基"},
	"algorithm": {"算法"}, "hash table": {"哈希表"},
}

func expandQuery(q string) []string {
	lower := strings.ToLower(q)
	var extra []string
	for zh, ens := range zh2en {
		if strings.Contains(q, zh) {
			extra = append(extra, ens...)
		}
	}
	for en, zhs := range en2zh {
		if strings.Contains(lower, en) {
			for _, zh := range zhs {
				extra = append(extra, tokens(zh)...)
			}
		}
	}
	if len(extra) > 12 {
		extra = extra[:12]
	}
	return extra
}

// kbOnly 判断模型是否走“知识库直答”（不依赖生成模型）。
func kbOnly(defaults string) bool {
	if strings.TrimSpace(defaults) == "" {
		return false
	}
	var d map[string]any
	if json.Unmarshal([]byte(defaults), &d) != nil {
		return false
	}
	v, _ := d["kb_only"].(bool)
	return v
}

// composeKBAnswer 用检索到的权威原文拼一份可直接阅读的答复。
func composeKBAnswer(query string, hits []kbHit) string {
	var b strings.Builder
	if len(hits) == 0 {
		b.WriteString("没有在该专家的知识库里检索到与「")
		b.WriteString(query)
		b.WriteString("」直接相关的条目。可以换一种说法，或改用更具体的关键词（例如协议名、漏洞类型、攻击面）。")
		return b.String()
	}
	b.WriteString("基于知识库检索到的权威资料，关于「")
	b.WriteString(query)
	b.WriteString("」要点如下：\n\n")
	for i, h := range hits {
		b.WriteString(itoa(i + 1))
		b.WriteString(". ")
		text := strings.TrimSpace(strings.Join(strings.Fields(h.Text), " "))
		if len([]rune(text)) > 420 {
			text = string([]rune(text)[:420]) + "…"
		}
		b.WriteString(text)
		b.WriteString("\n   来源：")
		b.WriteString(h.Source)
		if h.URL != "" {
			b.WriteString("（")
			b.WriteString(h.URL)
			b.WriteString("）")
		}
		b.WriteString("\n\n")
	}
	b.WriteString("以上内容为公开教材与标准的原文摘录，未经过生成模型改写。")
	return b.String()
}

// writeOpenChatAnswer 以 OpenAI 兼容结构返回专家直答结果，并附带检索明细。
func writeOpenChatAnswer(w http.ResponseWriter, m *modelRow, answer string, hits []kbHit) {
	created := time.Now().Unix()
	writeJSON(w, http.StatusOK, map[string]any{
		"id":      "chatcmpl-" + m.ID + "-" + itoa(int(created)),
		"object":  "chat.completion",
		"created": created,
		"model":   m.ID,
		"choices": []map[string]any{{
			"index":         0,
			"finish_reason": "stop",
			"message": map[string]string{
				"role":    "assistant",
				"content": answer,
			},
		}},
		"usage":        map[string]int{"prompt_tokens": 0, "completion_tokens": 0, "total_tokens": 0},
		"variant":      m.KB,
		"variant_name": expertVariants[m.KB],
		"hits":         hits,
	})
}
