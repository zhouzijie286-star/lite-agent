package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

func (a *app) profile(route string) profile {
	return a.namedProfile(route, a.get("model:"+route))
}
func (a *app) namedProfile(route, name string) profile {
	p, ok := a.cfg.Models[name]
	if !ok {
		p = a.cfg.Models[a.cfg.Default]
	}
	if v := a.get("effort:" + route + ":" + p.key()); v != "" {
		for _, allowed := range p.efforts() {
			if allowed == v {
				p.Think = v
			}
		}
	}
	return p
}

type run struct {
	started                     time.Time
	channel                     binding
	sentMedia                   map[string]bool
	media                       []attachment
	userIndex                   int
	approval                    sync.Mutex
	failed                      bool
	compacting                  bool
	ticket                      string
	decision                    chan bool
	deadline                    time.Time
	steer                       []string
	a                           *app
	route, id                   string
	ctx                         context.Context
	cancel                      context.CancelFunc
	p                           profile
	mu                          sync.Mutex
	calls, used, active, queued int
	phase                       string
	event                       int
	notify                      func(string)
}

func (a *app) newRun(route string) *run {
	return a.runWithProfile(route, a.profile(route))
}
func (a *app) runWithProfile(route string, p profile) *run {
	var ctx context.Context
	var cancel context.CancelFunc
	if p.TaskSeconds > 0 {
		ctx, cancel = context.WithTimeout(context.Background(), time.Duration(p.TaskSeconds)*time.Second)
	} else {
		ctx, cancel = context.WithCancel(context.Background())
	}
	return &run{started: time.Now(), a: a, route: route, id: randomID(), ctx: ctx, cancel: cancel, p: p, phase: "运行"}
}
func estimate(v any) int { return utf8.RuneCount(encode(v)) + 16 }
func (j *run) reserve(p profile, in, guard int) (int, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := min(p.Output, p.Window-in)
	if j.p.Tokens > 0 {
		out = min(out, j.p.Tokens-j.used-guard)
	}
	if j.ctx.Err() != nil || out <= 0 || j.p.Calls > 0 && j.calls >= j.p.Calls {
		return 0, false
	}
	j.calls++
	j.used += guard + out
	return out, true
}

type choice struct {
	Message msg
	Finish  string `json:"finish_reason"`
}
type usage struct {
	In  *int `json:"prompt_tokens"`
	Out *int `json:"completion_tokens"`
}

func (u usage) known() (int, int, bool) {
	if u.In == nil || u.Out == nil || *u.In < 0 || *u.Out < 0 {
		return 0, 0, false
	}
	return *u.In, *u.Out, true
}

type completion struct {
	Choices []choice
	Usage   usage
}

func (j *run) ask(m []msg, tools []obj) (msg, error) {
	return j.askWith(j.p, m, tools)
}
func (j *run) askWith(p profile, m []msg, tools []obj) (msg, error) {
	return j.requestModel(p, m, tools, false)
}
func (j *run) requestModel(p profile, m []msg, tools []obj, mainTurn bool) (msg, error) {
	body := obj{"model": p.Model, "messages": m}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	if p.Think != "" {
		body[p.EffortField] = p.Think
	}
	in := estimate(body)
	guard := len(encode(body)) + 64
	cost := 0
	if mainTurn {
		cost = j.attach(body, m, p)
	}
	guard += cost
	out, ok := j.reserve(p, in+cost, guard)
	if !ok {
		return msg{}, fmt.Errorf("上下文或任务预算不足，已停止")
	}
	body[p.OutputField] = out
	if p.Stream {
		body["stream"] = true
		body["stream_options"] = obj{"include_usage": true}
	}
	a := j.a
	key := p.credential()
	if strings.TrimSpace(key) == "" {
		return msg{}, fmt.Errorf("未提供当前供应商的密钥，请检查 config.yaml 中的 api_key_env。")
	}
	url := strings.TrimRight(p.Endpoint, "/") + p.RequestPath
	req, e := http.NewRequestWithContext(j.ctx, "POST", url, bytes.NewReader(encode(body)))
	if e != nil || req.URL.Scheme != "https" || req.URL.User != nil {
		return msg{}, fmt.Errorf("请配置 HTTPS 接口")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	client := a.http
	client.Timeout = time.Duration(p.RequestSeconds) * time.Second
	session := a.get("session:" + j.route)
	a.exec("insert into request_counts(route,s,n) values(?,?,1) on conflict(route,s) do update set n=n+1", j.route, session)
	res, e := client.Do(req)
	if e != nil {
		if j.ctx.Err() != nil {
			return msg{}, j.ctx.Err()
		}
		return msg{}, fmt.Errorf("模型网络连接失败或超时，结果未知，未自动重试。")
	}
	defer res.Body.Close()
	if res.StatusCode == 401 || res.StatusCode == 403 {
		return msg{}, fmt.Errorf("密钥无效或无权限，请检查该供应商的环境变量和权限。")
	}
	if res.StatusCode == http.StatusTooManyRequests {
		return msg{}, fmt.Errorf("模型限流（HTTP 429），请稍后再试，未自动重试。")
	}
	if res.StatusCode != 200 {
		return msg{}, fmt.Errorf("模型接口 HTTP %d", res.StatusCode)
	}
	var c completion
	input := io.LimitReader(res.Body, p.ResponseBytes)
	if p.Stream {
		e = j.stream(input, &c, mainTurn && a.get("preview:"+j.route+":"+p.key()) == "on")
	} else {
		e = json.NewDecoder(input).Decode(&c)
	}
	if e != nil || len(c.Choices) == 0 {
		return msg{}, fmt.Errorf("模型响应无效")
	}
	u := c.Usage
	if in, outTokens, ok := u.known(); ok && in+outTokens > 0 {
		j.mu.Lock()
		j.used += in + outTokens - guard - out
		j.mu.Unlock()
		a.exec("insert into metering values(?,?,?,?,?,?)", j.route, p.Alias, in, outTokens, (float64(in)*p.InputPrice+float64(outTokens)*p.OutputPrice)/1e6, a.get("session:"+j.route))
	}
	x := c.Choices[0]
	if j.ctx.Err() != nil {
		return msg{}, j.ctx.Err()
	}
	if x.Finish == "length" {
		return msg{}, fmt.Errorf("模型输出达到上限，请调整输出预算")
	}
	if x.Message.Content == "" && len(x.Message.Calls) == 0 {
		return msg{}, fmt.Errorf("模型未返回正文")
	}
	x.Message.Role = "assistant"
	return x.Message, nil
}
func (a *app) model(m []msg) (string, bool) {
	j := a.newRun("setup")
	defer j.cancel()
	r, e := j.askWith(a.cfg.Models[a.cfg.Default], m, nil)
	if e != nil {
		return e.Error(), false
	}
	return r.Content, true
}
func (a *app) usage(route string) string {
	p := a.profile(route)
	s := route + "/" + a.get("session:"+route)
	var lines []string
	rows, e := a.db.Query("select model,coalesce(sum(i),0),coalesce(sum(o),0),count(*) from metering where route=? and ifnull(s,'')=? group by model order by sum(i)+sum(o) desc", route, a.get("session:"+route))
	must(e)
	type row struct {
		model   string
		in, out int
		calls   int
	}
	var all []row
	for rows.Next() {
		var r row
		must(rows.Scan(&r.model, &r.in, &r.out, &r.calls))
		all = append(all, r)
	}
	must(rows.Err())
	must(rows.Close())
	attempts := a.num("select coalesce(sum(n),0) from request_counts where route=? and s=?", route, a.get("session:"+route))
	lines = append(lines, fmt.Sprintf("本次会话用量 · 新版记录的请求尝试 %d 次", attempts))
	if len(all) == 0 {
		lines = append(lines, "暂无用量报告（未上报不代表没有调用）")
	}
	for _, r := range all {
		lines = append(lines, fmt.Sprintf("模型：%s\n输入：%s\n输出：%s\n合计：%s\n收到用量报告：%d 次", r.model, comma(r.in), comma(r.out), comma(r.in+r.out), r.calls))
	}
	var cost float64
	must(a.db.QueryRow("select coalesce(sum(cost),0) from metering where route=? and ifnull(s,'')=?", route, a.get("session:"+route)).Scan(&cost))
	if cost > 0 {
		lines = append(lines, fmt.Sprintf("已配单价估算 $%.4f，未配价格的不计", cost))
	}
	hist := a.history(s)
	rules, persona, memory := 0, 0, 0
	for _, k := range order {
		n := estimate(read(a.ws + k + ".md"))
		switch k {
		case "AGENTS", "TOOLS":
			rules += n
		case "MEMORY":
			memory += n
		default:
			persona += n
		}
	}
	conv := estimate(hist)
	tools := 0
	if p.Tools {
		j := a.newRun(route)
		defer j.cancel()
		if telegram(route) || wechat(route) {
			j.channel.Owner = "bound"
		}
		tools = estimate(j.schemas())
	}
	total := persona + rules + memory + tools + conv
	pct := func(n int) int {
		if total <= 0 {
			return 0
		}
		return n * 100 / total
	}
	win := 0
	if p.Window > 0 {
		win = total * 100 / p.Window
	}
	lines = append(lines, fmt.Sprintf("上下文：%s / %s（%d%%）", comma(total), comma(p.Window), win))
	lines = append(lines, fmt.Sprintf("估算剩余 %s · 输出上限 %s", comma(max(0, p.Window-total)), comma(p.Output)))
	lines = append(lines, "构成（估算）")
	lines = append(lines, fmt.Sprintf("• 人格：约 %s（%d%%）", comma(persona), pct(persona)))
	lines = append(lines, fmt.Sprintf("• 规则：约 %s（%d%%）", comma(rules), pct(rules)))
	lines = append(lines, fmt.Sprintf("• 记忆：约 %s（%d%%）", comma(memory), pct(memory)))
	lines = append(lines, fmt.Sprintf("• 工具定义：约 %s（%d%%）", comma(tools), pct(tools)))
	lines = append(lines, fmt.Sprintf("• 对话：约 %s（%d%%）", comma(conv), pct(conv)))
	lines = append(lines, "按字符估算，不是供应商的分词")
	return strings.Join(lines, "\n")
}
func comma(n int) string {
	s := fmt.Sprint(n)
	if n < 0 {
		return "-" + comma(-n)
	}
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
func (a *app) think(route, text string) string {
	p := a.profile(route)
	v, key, _ := strings.Cut(strings.TrimSpace(strings.TrimPrefix(text, "/think")), " ")
	if a.unavailable(route) {
		return "模型配置已失效，请重新选择。"
	}
	if v != "" {
		if (telegram(route) || key != "") && key != p.key() {
			return "面板已过期，请重新选择。"
		}
		allowed := false
		for _, option := range p.efforts() {
			if option == v {
				allowed = true
			}
		}
		if !allowed {
			return "不支持该档位，未更改。"
		}
		a.put("effort:"+route+":"+p.key(), v)
	}
	s := "思考 · " + p.Alias + " · 请求档位：" + thinkLabel(a.profile(route).Think)
	if a.profile(route).Think == "" {
		s = "思考 · " + p.Alias + " · 未指定，跟随接口默认"
	}
	if !telegram(route) {
		s += "\n/think " + strings.Join(p.efforts(), " | ")
	}
	return s
}
