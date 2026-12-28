package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

func versionLabel() string {
	label := "Lite Agent · M3"
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				label += " · " + s.Value[:min(8, len(s.Value))]
			case "vcs.modified":
				if s.Value == "true" {
					label += " + 本地修改"
				}
			}
		}
	}
	return label
}

type tgPanel struct {
	text  string
	items []button
}

func (k *tgPanel) add(label, data string) { k.items = append(k.items, button{label, data}) }

// Keep only navigable pages, never replay a mutating command as Back.
type panelHistory struct {
	mu    sync.Mutex
	paths map[string][]string
}

func pageTarget(input string) string {
	cmd, arg, _ := strings.Cut(input, " ")
	switch cmd {
	case "/help", "/start":
		return "/help"
	case "/verbose", "/preview":
		return "/settings"
	case "/pick", "/switch":
		// A selection result is a child of the list. Back must never replay a selection.
		return "/model list"
	case "/model":
		return "/model"
	case "/dropqueue":
		return "/queue"
	case "/sessions":
		_, n, _ := strings.Cut(arg, " ")
		return fmt.Sprintf("/sessions page %d", pageNum(n))
	case "/models", "/vendors":
		return fmt.Sprintf("/vendors %d", pageNum(arg))
	case "/catalog":
		if len(input) <= 64 {
			return input
		}
	case "/schedule", "/settings", "/about", "/tasks", "/doctor", "/skills", "/workspace", "/soul", "/version", "/permissions", "/think", "/queue", "/status", "/usage", "/context", "/compress":
		return cmd
	}
	return ""
}

func (h *panelHistory) navigate(key, input string, k *tgPanel) []string {
	target := pageTarget(input)
	if target == "" {
		return nil
	}
	var path []string
	if key != "" {
		h.mu.Lock()
		path = slices.Clone(h.paths[key])
		h.mu.Unlock()
	}
	// Paging and changing a preference update the same screen.
	screen := func(link string) string {
		cmd, _, _ := strings.Cut(link, " ")
		switch cmd {
		case "/vendors":
			return "/model"
		case "/sessions", "/catalog":
			return cmd
		}
		return link
	}
	for i, old := range path {
		if screen(old) == screen(target) {
			path = path[:i]
			break
		}
	}
	if len(path) > 0 {
		k.add("‹ 返回", path[len(path)-1])
	}
	return append(path, target)
}

func (h *panelHistory) remember(key string, path []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(path) == 0 {
		delete(h.paths, key)
		return
	}
	if h.paths == nil {
		h.paths = make(map[string][]string)
	}
	if _, ok := h.paths[key]; !ok && len(h.paths) >= 256 {
		for old := range h.paths {
			delete(h.paths, old)
			break
		}
	}
	h.paths[key] = path
}

func marked(label string, yes bool) string {
	if yes {
		return "✓ " + label
	}
	return label
}
func (k *tgPanel) toggle(label, command string, on bool) {
	if on {
		k.add(label+" · 开", command+" off")
	} else {
		k.add(label+" · 关", command+" on")
	}
}

// Only the inbound command selects controls. Model output never creates actions.
func (a *app) panel(route, input, answer string) tgPanel {
	k := tgPanel{text: answer}
	if !strings.HasPrefix(input, "/") {
		return k
	}
	cmd, arg, _ := strings.Cut(input, " ")
	p := a.profile(route)
	strict := a.get("policy:"+route) == "strict"
	mode := "普通"
	if strict {
		mode = "严格"
	}
	switch cmd {
	case "/help", "/start":
		k.text = "Lite Agent · " + cut(p.Alias, 42) + "\n直接发消息开始聊天。"
		k.text += "\n当前：" + a.lastTopic(route+"/"+a.get("session:"+route))
		if _, ok := a.runs.Load(route); ok {
			k.text += "\n有任务正在运行，普通消息会排队。"
			k.add("查看当前任务", "/status")
		}
		k.add("换模型", "/model")
		k.add("新对话", "/new")
		k.add("历史对话", "/sessions")
		k.add("思考", "/think")
		k.add("本次用量", "/usage")
		k.add("定时任务", "/schedule")
		k.add("设置", "/settings")
	case "/settings", "/preview", "/verbose":
		k.text = fmt.Sprintf("设置 · %s\n%s · %s权限", cut(p.Alias, 42), cut(p.Provider, 42), mode)
		if strings.Contains(answer, "过期") {
			k.text += "\n" + answer
		}
		k.add("切换模型", "/model")
		if !a.unavailable(route) {
			if p.Stream {
				on := a.get("preview:"+route+":"+p.key()) == "on"
				label, next := "回复预览 · 关", "on"
				if on {
					label, next = "回复预览 · 开", "off"
				}
				k.add(label, "/preview "+next+" "+p.key())
			}
			if p.Tools {
				k.toggle("工具提示", "/verbose", a.get("verbose:"+route) == "on")
			}
		} else {
			k.text += "\n模型配置已失效，请重新选择。"
		}
		k.add("权限 · "+mode, "/permissions")
		k.add("关于与诊断", "/about")
	case "/about":
		k.add("执行身份", "/doctor")
		k.add("工作区", "/workspace")
		k.add("技能目录", "/skills")
		k.add("人格", "/soul")
		k.add("任务记录", "/tasks")
	case "/permissions":
		k.text = "权限 · " + mode + "\n普通：危险命令、敏感文件变更和修改六份固定注入文件都需批准。\n严格：命令、文件、网页、分派及发送附件前请求批准。权限不等于系统隔离。"
		k.add(marked("普通", !strict), "/permissions normal")
		k.add(marked("严格", strict), "/permissions strict")
	case "/think":
		k.text = answer
		pref := a.profile(route).Think
		if !a.unavailable(route) {
			for _, v := range p.efforts() {
				k.add(marked(thinkLabel(v), pref == v), "/think "+v+" "+p.key())
			}
		}
	case "/model", "/pick", "/switch", "/vendors", "/catalog", "/models":
		return a.modelPanel(route, cmd, arg, answer)
	case "/sessions":
		_, page, _ := strings.Cut(arg, " ")
		k = a.historyPanel(route, answer, pageNum(page))
	case "/approve", "/deny":
		k.add("查看任务", "/status")
	case "/queue":
		text, key, n := a.queueView(route)
		k.text = text
		if key != "" {
			k.add(fmt.Sprintf("确认清空 %d 条排队消息", n), "/dropqueue "+key)
		}
	case "/dropqueue":
		if strings.Contains(answer, "已变化") {
			k.add("重新查看队列", "/queue")
		}
	case "/status":
		if v, ok := a.runs.Load(route); ok {
			j := v.(*run)
			j.mu.Lock()
			k.text = fmt.Sprintf("当前任务 · %s\n%s · 耗时 %s\n模型调用 %d / %s\n子代理 %d 运行中 · %d 排队\n预算占用 %s / %s", cut(j.p.Alias, 42), cut(j.phase, 80), time.Since(j.started).Truncate(time.Second), j.calls, quota(j.p.Calls), j.active, j.queued, comma(j.used), quota(j.p.Tokens)) + j.workerWait()
			if j.ctx.Err() == nil {
				k.add("停止任务", "/stop "+j.id)
				k.add("刷新", "/status")
				if !j.compacting {
					k.text += "\n补充要求：/steer 内容"
				}
			} else {
				k.text = "正在结束任务…"
			}
			j.mu.Unlock()
		}
		if ids, _ := a.queued(route); len(ids) > 0 {
			k.add(fmt.Sprintf("等待消息 %d 条", len(ids)), "/queue")
		}
	case "/usage", "/context":
		if a.num("select exists(select 1 from turns where s=?)", route+"/"+a.get("session:"+route)) != 0 {
			k.add("压缩历史", "/compress")
		}
	case "/compress":
		k.add("确认压缩", "/compact "+a.compactKey(route))
	case "/compact":
		if arg == "" {
			k.add("确认压缩", "/compact "+a.compactKey(route))
		}
	}
	return k
}

func (a *app) editPanel(b binding, id int64, k tgPanel) string {
	var r struct {
		OK          bool
		Description string
		Result      struct{ Message_id int64 }
	}
	code := a.requestJSON(b.tg("editMessageText"), obj{"chat_id": b.Owner, "message_id": id, "text": k.text, "reply_markup": keyboard(k.items)}, nil, &r, true)
	if code == 200 && r.OK && r.Result.Message_id == id {
		return "sent"
	}
	if code == 400 {
		if strings.Contains(r.Description, "message is not modified") {
			return "sent"
		}
		if strings.Contains(r.Description, "message to edit not found") || strings.Contains(r.Description, "message can't be edited") {
			return "missing"
		}
	}
	if code >= 400 && code < 500 {
		return "failed"
	}
	return "unknown"
}

const panelSize = 6

func pageNum(s string) int {
	n, err := strconv.ParseUint(s, 10, 24)
	if err != nil {
		return 0
	}
	return int(n)
}
func (k *tgPanel) pages(cmd string, page int, more bool) {
	if page > 0 {
		k.add("‹ 上一页", fmt.Sprintf("%s %d", cmd, page-1))
	}
	if more {
		k.add("下一页 ›", fmt.Sprintf("%s %d", cmd, page+1))
	}
}

// Names can exceed Telegram's 64-byte callback limit. Never address a model by
// list position: a config reorder must not silently change the target.
func choiceKey(name string) string { return fmt.Sprintf("%.12x", sha256.Sum256([]byte(name))) }
func resolveChoice(names []string, key string) string {
	for _, v := range names {
		if choiceKey(v) == key {
			return v
		}
	}
	return ""
}
func (k *tgPanel) choices(names []string, current, selectCmd, pageCmd string, page int) {
	if page*panelSize >= len(names) {
		page = 0
	}
	end := min((page+1)*panelSize, len(names))
	for _, name := range names[page*panelSize : end] {
		k.add(marked(cut(name, 28), name == current), selectCmd+" "+choiceKey(name))
	}
	k.pages(pageCmd, page, end < len(names))
}

func (a *app) historyPanel(route, answer string, page int) tgPanel {
	current := route + "/" + a.get("session:"+route)
	rows, e := a.db.Query(`select h.s,h.n,t.body,coalesce(u.at,0) from (
 select s,count(*) n,min(id) first,max(id) last from turns where substr(s,1,length(?))=?
 group by s order by last desc limit ? offset ?) h join turns t on t.id=h.first left join session_activity u on u.s=h.s order by h.last desc`, route+"/", route+"/", panelSize+1, page*panelSize)
	must(e)
	defer rows.Close()
	k := tgPanel{text: fmt.Sprintf("%s · 第 %d 页", answer, page+1)}
	more := false
	for rows.Next() {
		if len(k.items) == panelSize {
			more = true
			break
		}
		var s, raw string
		var n int
		var at int64
		must(rows.Scan(&s, &n, &raw, &at))
		var turn []msg
		title := "未命名会话"
		if json.Unmarshal([]byte(raw), &turn) == nil {
			for _, m := range turn {
				if m.Role == "user" && strings.TrimSpace(m.Content) != "" {
					line, _, _ := strings.Cut(strings.TrimSpace(m.Content), "\n")
					title = cut(strings.Join(strings.Fields(line), " "), 22)
					break
				}
			}
		}
		id := strings.TrimPrefix(s, route+"/")
		if id == "" {
			id = "first"
		}
		if at > 0 {
			title += " · " + time.Unix(at, 0).Format("01-02 15:04")
		}
		k.add(marked(fmt.Sprintf("%s · %d 轮", title, n), s == current), fmt.Sprintf("/sessions %s %d", id, page))
	}
	must(rows.Err())
	if len(k.items) == 0 {
		k.text += "\n这一页还没有会话。"
	}
	k.pages("/sessions page", page, more)
	return k
}
