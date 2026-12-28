package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

func telegram(r string) bool { return strings.HasPrefix(r, `["tg",`) }
func wechat(r string) bool   { return strings.HasPrefix(r, `["wx",`) }
func (p profile) key() string {
	return choiceKey(string(encode([]string{p.Provider, p.Endpoint, p.Alias, p.Model, p.ThinkingAPI})))
}
func (p profile) hasKey() bool { return strings.TrimSpace(p.credential()) != "" }
func (p profile) efforts() []string {
	return []string{"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"}
}
func (a *app) recentModels(route string) []string {
	var recent []string
	json.Unmarshal([]byte(a.get("recent:"+route)), &recent)
	var names []string
	seen := map[string]bool{}
	for _, x := range append(append([]string{a.profile(route).Alias}, recent...), a.models()...) {
		if !seen[x] && a.cfg.Models[x].Alias != "" {
			names = append(names, x)
			seen[x] = true
		}
	}
	return names
}
func (a *app) target(key string) (profile, bool) {
	for _, p := range a.cfg.Models {
		if key == p.key() {
			return p, true
		}
	}
	return profile{}, false
}
func (a *app) selectionKey(r string, to profile) string {
	return choiceKey(a.profile(r).key() + "/" + a.get("session:"+r) + "/" + to.key())
}
func (a *app) chooseModel(r, cmd, arg string) string {
	current := a.profile(r)
	if cmd == "/model" && (arg == "" || arg == "list") {
		s := current.modelTitle(r)
		if a.unavailable(r) {
			s = "原模型配置已失效，请重新选择"
		} else if !current.hasKey() {
			s += " · 缺少密钥"
		}
		if !telegram(r) {
			s += "\n用 /model 别名 切换"
			for _, name := range a.recentModels(r) {
				p := a.cfg.Models[name]
				s += "\n" + name + " · " + p.Provider
				if !p.hasKey() {
					s += "（缺密钥）"
				}
			}
		}
		return s
	}
	to, ok := a.cfg.Models[arg]
	mode := ""
	if cmd == "/pick" {
		to, ok = a.target(arg)
	}
	if cmd == "/switch" {
		mode, arg, _ = strings.Cut(arg, " ")
		ok = false
		for _, v := range a.cfg.Models {
			if a.selectionKey(r, v) == arg {
				to = v
				ok = true
				break
			}
		}
		if mode != "keep" && mode != "new" {
			ok = false
		}
	}
	if !ok {
		return "模型不存在或选择已过期，请重新选择。"
	}
	if !to.hasKey() {
		return "缺少密钥，未切换。请检查 api_key_env。"
	}
	if mode == "" && (a.unavailable(r) || current.Provider != to.Provider || current.Endpoint != to.Endpoint) && a.num("select exists(select 1 from turns where s=?)", r+"/"+a.get("session:"+r)) != 0 {
		token := a.selectionKey(r, to)
		warning := "将切换到 " + to.Provider + " · " + to.Alias + "。继续会发送当前对话历史；新对话仍会带入长期记忆。"
		if telegram(r) {
			return warning + "\n#" + token
		}
		return warning + "\n带历史：/switch keep " + token + "\n新对话：/switch new " + token
	}
	recent := a.recentModels(r)
	recent = recent[:min(len(recent), panelSize)]
	tx, e := a.db.Begin()
	must(e)
	defer tx.Rollback()
	for k, v := range map[string]string{"recent:": string(encode(recent)), "model:": to.Alias, "selected:": to.key()} {
		_, e = tx.Exec("replace into kv values(?,?)", k+r, v)
		must(e)
	}
	if mode == "new" {
		_, e = tx.Exec("replace into kv values(?,?)", "session:"+r, fmt.Sprint(time.Now().UnixNano()))
		must(e)
	}
	must(tx.Commit())
	if telegram(r) {
		return to.modelTitle(r)
	}
	return to.modelTitle(r) + "，下条消息起使用（未验证接口）。"
}
func (p profile) modelTitle(route string) string {
	if telegram(route) {
		return "现在在用「" + p.Model + "」"
	}
	return "现在用 " + p.Alias + " · " + p.Provider
}
func (a *app) unavailable(r string) bool {
	name := a.get("model:" + r)
	if name == "" {
		return false
	}
	p, ok := a.cfg.Models[name]
	id := a.get("selected:" + r)
	return !ok || id != "" && p.key() != id
}
func (a *app) modelPanel(r, cmd, arg, answer string) tgPanel {
	k := tgPanel{text: answer}
	p := a.profile(r)
	if s, key, yes := strings.Cut(answer, "\n#"); yes && len(key) == 24 {
		k.text = s
		k.add("带历史继续", "/switch keep "+key)
		k.add("开新对话", "/switch new "+key)

		return k
	}
	invalid := a.unavailable(r)
	if cmd != "/catalog" {
		page := 0
		if cmd == "/vendors" || cmd == "/models" {
			page = pageNum(arg)
			k.text = a.chooseModel(r, "/model", "")
		}
		current := p.Provider
		if invalid {
			current = ""
		}
		providers := a.providers()
		if page*panelSize >= len(providers) {
			page = 0
		}
		k.choices(providers, current, "/catalog", "/vendors", page)
		return k
	}
	key, n, _ := strings.Cut(arg, " ")
	provider := resolveChoice(a.providers(), key)
	if provider == "" {
		k.text = "列表已变更，请重新选择供应商。"
		k.choices(a.providers(), "", "/catalog", "/vendors", 0)
		return k
	}
	k.text = "选择模型 · " + cut(provider, 50)
	names := a.providerModels(provider)
	page := pageNum(n)
	if page*panelSize >= len(names) {
		page = 0
	}
	end := min((page+1)*panelSize, len(names))
	for _, alias := range names[page*panelSize : end] {
		v := a.cfg.Models[alias]
		label := cut(alias, 42)
		if !v.hasKey() {
			label += "（缺密钥）"
		}
		k.add(marked(label, alias == p.Alias && !invalid), "/pick "+v.key())
	}
	k.pages("/catalog "+key, page, end < len(names))
	return k
}
