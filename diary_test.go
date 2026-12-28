package main

import (
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func dayFile(a *app, n int) string {
	return a.ws + "memory/" + time.Now().AddDate(0, 0, n).Format("2006-01-02") + ".md"
}

const diaryOK = `{"choices":[{"message":{"content":"收到"}}]}`

func TestDiaryTool(t *testing.T) {
	a := fixture(t)
	path := dayFile(a, 0)
	save(path, []byte("手写"))
	var payload string
	calls := 0
	a.http.Transport = wire(func(q *http.Request) string {
		b, _ := io.ReadAll(q.Body)
		payload = string(b)
		calls++
		if calls == 2 {
			return `{"choices":[{"message":{"tool_calls":[{"id":"note","type":"function","function":{"name":"append_diary","arguments":"{\"text\":\"周日出发\"}"}}]}}]}`
		}
		return diaryOK
	})
	check(t, a.reply("local", "你好") == "收到")
	check(t, read(path) == "手写" && strings.Contains(payload, "append_diary"))
	check(t, a.reply("local", "行程敲定了") == "收到" && calls == 3)
	check(t, strings.HasPrefix(read(path), "手写\n") && strings.Contains(a.search("周日出发"), "周日出发"))
	j := a.newRun("local")
	defer j.cancel()
	var c call
	c.Function.Name = "append_diary"
	before := read(path)
	for _, x := range []string{"周日出发", "密码 abc", "memory-only"} {
		c.Function.Arguments = string(encode(obj{"text": x}))
		j.tool(c, "")
		check(t, read(path) == before)
	}
	other := a.dir + "other"
	save(other, []byte("安全"))
	must(os.Rename(path, path+".old"))
	must(os.Symlink(other, path))
	c.Function.Arguments = `{"text":"越界"}`
	j.tool(c, "")
	check(t, read(other) == "安全")
}
func TestDiaryStart(t *testing.T) {
	a := fixture(t)
	var last string
	a.http.Transport = wire(func(q *http.Request) string { b, _ := io.ReadAll(q.Body); last = string(b); return diaryOK })
	save(dayFile(a, -2), []byte("过期内容"))
	save(dayFile(a, -1), []byte("昨天内容"))
	save(dayFile(a, 0), []byte("今天内容\n密码 abc"))
	a.reply("local", "你好")
	check(t, strings.Contains(last, "今天内容") && strings.Contains(last, "昨天内容") && !strings.Contains(last, "过期内容") && !strings.Contains(last, "密码 abc"))
	save(dayFile(a, 0), []byte("更新内容"))
	a.reply("local", "继续")
	check(t, !strings.Contains(last, "更新内容") && strings.Contains(last, "今天内容"))
	a.reply("local", "/new")
	a.reply("local", "再见")
	check(t, strings.Contains(last, "更新内容") && !strings.Contains(last, "今天内容"))
	a.put("policy:local", "strict")
	a.reply("local", "严格")
	check(t, !strings.Contains(last, "更新内容") && !strings.Contains(last, "append_diary"))
}
func TestDiaryCompact(t *testing.T) {
	for _, strict := range []bool{false, true} {
		a := fixture(t)
		if strict {
			a.put("policy:local", "strict")
		}
		calls := 0
		var payload string
		a.http.Transport = wire(func(q *http.Request) string {
			b, _ := io.ReadAll(q.Body)
			payload = string(b)
			calls++
			return `{"choices":[{"message":{"content":"{\"summary\":\"会话摘要\",\"diary\":\"确定周五验收\"}"}}]}`
		})
		for i := 0; i < 8; i++ {
			a.exec("insert into turns(s,body) values(?,?)", "local/", string(encode([]msg{{Role: "user", Content: strings.Repeat("讨论", 300)}, {Role: "assistant", Content: "周五验收"}})))
		}
		j := a.newRun("local")
		defer j.cancel()
		must(j.compact("local/", 3500, false))
		check(t, a.summary("local/").Text == "会话摘要" && calls == 2)
		check(t, strings.Contains(payload, "diary") != strict)
		check(t, strings.Contains(read(dayFile(a, 0)), "确定周五验收") != strict)
		must(j.compact("local/", 10000, true))
		check(t, strings.Count(read(dayFile(a, 0)), "确定周五验收") <= 1)
	}
}
