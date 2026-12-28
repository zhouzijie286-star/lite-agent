package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	_ "github.com/mattn/go-sqlite3"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type obj = map[string]any
type app struct {
	timers  sync.Mutex
	panels  panelHistory
	runs    sync.Map
	notices sync.Map
	writes  sync.Mutex
	dir, ws string
	cfg     config
	db      *sql.DB
	http    http.Client
	mu      sync.Mutex
}

func must(e error) {
	if e != nil {
		panic(e)
	}
}
func encode(v any) []byte        { b, e := json.Marshal(v); must(e); return b }
func save(path string, b []byte) { must(saveAtomic(path, b)) }
func saveAtomic(path string, b []byte) error {
	f, e := os.CreateTemp(filepath.Dir(path), ".write-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if _, e = f.Write(b); e == nil {
		e = f.Sync()
	}
	closeErr := f.Close()
	if e != nil {
		return e
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}
func read(p string) string {
	b, e := os.ReadFile(p)
	if errors.Is(e, os.ErrNotExist) {
		return ""
	}
	must(e)
	return string(b)
}

var order = []string{"AGENTS", "SOUL", "IDENTITY", "USER", "TOOLS", "MEMORY"}

func open(dir string) *app {
	a := &app{dir: dir + "/", ws: dir + "/workspace/", http: http.Client{Timeout: 70 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	for _, p := range []string{"", "work", "workspace/memory", "workspace/skills", "secrets", "data", "backups"} {
		must(os.MkdirAll(a.dir+p, 0700))
	}
	st, e := os.Stat(dir)
	must(e)
	if st.Mode().Perm()&077 != 0 {
		panic("private directory required")
	}
	a.cfg = loadConfig(a.dir + "config.yaml")
	for k, v := range map[string]string{"SOUL": "说话短、直接，有自己的判断。不同意就说不同意，做不到就说做不到。", "IDENTITY": "我是 Lite Agent。", "USER": "用户偏好", "AGENTS": "保护隐私，不虚构执行结果。", "TOOLS": "工具能力以当前请求为准。", "MEMORY": "长期记忆", "HEARTBEAT": "未启用", "BOOTSTRAP": "可选：告诉我该怎么称呼你，或回车跳过。"} {
		p := a.ws + k + ".md"
		if _, e := os.Lstat(p); os.IsNotExist(e) {
			save(p, []byte(v+"\n"))
		}
	}
	a.db, e = sql.Open("sqlite3", a.dir+"data/state.db?_journal_mode=WAL&_synchronous=FULL&_busy_timeout=5000")
	must(e)
	a.db.SetMaxOpenConns(1)
	a.exec(`create table if not exists kv(k text primary key,v text);create table if not exists turns(id integer primary key,s text,body text);create index if not exists history on turns(s,id);create table if not exists events(id integer primary key,route text,native text,input text,handle text,state text default 'pending',answer text,receipt text,unique(route,native));`)
	// Exclusive data-directory lock: no previous run can still page these results.
	a.exec(`delete from kv where k glob 'result:*'`)
	a.exec("create table if not exists session_activity(s text primary key,at integer)")
	a.exec("create table if not exists request_counts(route text,s text,n integer,primary key(route,s))")
	a.exec("create table if not exists metering(route text,model text,i integer,o integer,cost real,s text)")
	if _, e := a.db.Exec("alter table metering add column s text"); e != nil && !strings.Contains(e.Error(), "duplicate column") {
		must(e)
	}
	a.exec(`create table if not exists effects(id text primary key,route text,event integer,state text,kind text);update events set state='unknown' where state='receiving' or (state='pending' and id in (select event from effects));update effects set state='unknown' where state='started'`)
	a.exec(`create table if not exists jobs(id text primary key,route text,state text,calls integer,used integer,event integer);update jobs set state='运行中断，待核实' where state='运行'`)
	a.initTimers()
	return a
}
func (a *app) exec(q string, x ...any)    { _, e := a.db.Exec(q, x...); must(e) }
func (a *app) num(q string, x ...any) int { var n int; must(a.db.QueryRow(q, x...).Scan(&n)); return n }
func (a *app) get(k string) string {
	var v string
	if e := a.db.QueryRow("select v from kv where k=?", k).Scan(&v); e != sql.ErrNoRows {
		must(e)
	}
	return v
}
func (a *app) put(k, v string) { a.exec("replace into kv values(?,?)", k, v) }
func (a *app) request(url string, in any, h map[string]string, out any) int {
	return a.requestJSON(url, in, h, out, false)
}
func (a *app) requestJSON(url string, in any, h map[string]string, out any, readBadRequest bool) int {
	method := "POST"
	var body io.Reader
	if in == nil {
		method = "GET"
	} else {
		body = bytes.NewReader(encode(in))
	}
	r, e := http.NewRequest(method, url, body)
	if e != nil || r.URL.Scheme != "https" || r.URL.User != nil {
		return -1
	}
	r.Header.Set("Content-Type", "application/json")
	for k, v := range h {
		r.Header.Set(k, v)
	}
	resp, e := a.http.Do(r)
	if e != nil {
		return -1
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 && !(readBadRequest && resp.StatusCode == 400) {
		return resp.StatusCode
	}
	b, e := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if e != nil || json.Unmarshal(b, out) != nil {
		return -1
	}
	return resp.StatusCode
}

type msg struct {
	Reason  string          `json:"reasoning_content,omitempty"`
	Role    string          `json:"role"`
	Content string          `json:"content"`
	Calls   json.RawMessage `json:"tool_calls,omitempty"`
	Call    string          `json:"tool_call_id,omitempty"`
}

func cut(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

func (a *app) reply(route, text string) string { return a.process(route, text, 0) }
func (a *app) process(route, text string, id int) string {
	return a.processMedia(route, text, id, nil, binding{})
}
func (a *app) processMedia(route, text string, id int, files []attachment, b binding) string {
	s := route + "/" + a.get("session:"+route)

	ans := ""
	var body []msg
	switch {
	case control(text):
		ans = a.task(route, text)
	case telegram(route) && text == "/compact":
		ans = "压缩历史会调用模型，可能计费。是否继续？"
	case strings.HasPrefix(text, "/compact ") && text != "/compact "+a.compactKey(route):
		ans = "确认已过期，请重新查看用量。"
	case a.unavailable(route) && (strings.HasPrefix(text, "/compact") || !strings.HasPrefix(text, "/")):
		ans = "原模型配置已失效，请用 /model 重新选择。"
	case text == "/compact" || strings.HasPrefix(text, "/compact "):
		before := estimate(a.history(s))
		j, started := a.begin(route, id, true)
		if !started {
			ans = "正在运行，追加用 /steer，停止用 /stop"
			break
		}
		defer j.finish()
		j.startTyping(b)
		if err := j.compact(s, j.p.Window-j.p.Output, true); err != nil {
			j.failed = true
			ans = err.Error()
		} else {
			ans = fmt.Sprintf("已压缩历史，原文保留。估算 %d → %d。", before, estimate(a.history(s)))
		}
	case text == "/usage" || text == "/context":
		ans = a.usage(route)
	case text == "/think" || strings.HasPrefix(text, "/think "):
		ans = a.think(route, text)
	case text == "/new":
		ans = "已开启新对话"
	case text == "":
		ans = "请发送文字。"
	case strings.HasPrefix(text, "/"):
		ans = a.menuCommand(route, s, text)
	default:
		m := []msg{{Role: "system", Content: a.system()}}
		u := msg{Role: "user", Content: text}
		j, started := a.start(route, id)
		if !started {
			ans = "正在运行，追加用 /steer，停止用 /stop"
			break
		}
		defer j.finish()
		j.startTyping(b)
		if notes := j.diaryContext(s); notes != "" {
			m = append(m, msg{Role: "user", Content: notes})
		}
		if err := j.compact(s, j.p.Window-j.p.Output-estimate(m)-estimate(u)-256, false); err != nil {
			j.failed = true
			ans = err.Error()
			break
		}
		m = append(m, a.history(s)...)
		j.media = files
		j.channel = b
		j.userIndex = len(m)
		turn, err := j.loop(m, u)
		if err != nil {
			j.failed = true
			ans = err.Error()
		} else {
			body = turn
			ans = body[len(body)-1].Content
		}
	}
	a.finishTurn(s, route, text, id, ans, body)
	return ans
}

func (a *app) finishTurn(s, route, text string, id int, ans string, body []msg) {
	t, e := a.db.Begin()
	must(e)
	defer t.Rollback()
	if id != 0 && body != nil {
		var state string
		must(t.QueryRow("select state from events where id=? and route=?", id, route).Scan(&state))
		if state != "pending" && state != "receiving" {
			return
		}
	}
	if text == "/new" {
		_, e = t.Exec("replace into kv values(?,?)", "session:"+route, fmt.Sprint(time.Now().UnixNano()))
		must(e)
	}
	if body != nil {
		_, e = t.Exec("replace into session_activity values(?,?)", s, time.Now().Unix())
		must(e)
		_, e = t.Exec("insert into turns(s,body) values(?,?)", s, string(encode(body)))
		must(e)
	}
	if id != 0 {
		_, e = t.Exec("update events set answer=?,state='ready' where id=?", ans, id)
		must(e)
	}
	must(t.Commit())
}
