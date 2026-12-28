package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"golang.org/x/sys/unix"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type localIssue string

func requireLocal(ok bool, s string) {
	if !ok {
		panic(localIssue(s))
	}
}

// Portable format is logical, not a copy of SQLite pages, scripts or credentials.
type moveRow struct {
	Type  string
	Key   string      `json:",omitempty"`
	Value string      `json:",omitempty"`
	ID    int64       `json:",omitempty"`
	At    int64       `json:",omitempty"`
	Turn  []msg       `json:",omitempty"`
	Timer *savedTimer `json:",omitempty"`
}
type savedTimer struct{ Kind, Body, Clock, Model, Last, State string }

const moveLimit = 16 << 20

var diaryName = regexp.MustCompile(`^memory/[0-9]{4}-[0-9]{2}-[0-9]{2}\.md$`)
var authText = regexp.MustCompile(`(?i)/(approve|deny|pair)\s+\S+|\b[0-9]{5,}:[a-z0-9_-]{20,}|\bsk-[a-z0-9_-]{12,}|(?i:bearer|password|api[_-]?key|token|authorization|密码|密钥)[\s:=：]+\S+`)

func moveDoc(s string) bool {
	if diaryName.MatchString(s) || s == "HEARTBEAT.md" || s == "BOOTSTRAP.md" {
		return true
	}
	for _, name := range order {
		if s == name+".md" {
			return true
		}
	}
	return false
}
func movePref(k string) bool {
	prefix, _, _ := strings.Cut(k, ":")
	switch prefix {
	case "session", "policy", "verbose", "effort", "preview", "timer-quiet", "timer-zone", "model", "selected", "recent":
		return strings.Contains(k, ":")
	}
	return k == "done"
}
func (a *app) moveScrubber() func(string) string {
	var keys []string
	for _, p := range a.cfg.Models {
		keys = append(keys, p.credential())
	}
	st, e := os.Lstat(a.dir + "secrets")
	must(e)
	requireLocal(st.IsDir(), "凭据目录不能为软链接")
	root, e := os.OpenRoot(a.dir + "secrets")
	must(e)
	defer root.Close()
	entries, e := os.ReadDir(a.dir + "secrets")
	must(e)
	for _, ent := range entries {
		if strings.HasSuffix(ent.Name(), ".media") {
			continue
		}
		f, e := regular(root, ent.Name())
		must(e)
		b, e := io.ReadAll(io.LimitReader(f, 65537))
		f.Close()
		must(e)
		requireLocal(len(b) <= 65536, "凭据文件异常")
		keys = append(keys, strings.TrimSpace(string(b)))
	}
	return func(s string) string {
		for _, k := range keys {
			if k != "" {
				s = strings.ReplaceAll(s, k, "[已隐藏]")
			}
		}
		return authText.ReplaceAllString(s, "[已隐藏]")
	}
}
func publicTurn(raw string, clean func(string) string) []msg {
	var turn, public []msg
	must(json.Unmarshal([]byte(raw), &turn))
	for _, m := range turn {
		if (m.Role == "user" || m.Role == "assistant") && m.Content != "" {
			public = append(public, msg{Role: m.Role, Content: clean(m.Content)})
		}
	}
	return public
}
func (a *app) exportMove(path string) {
	clean := a.moveScrubber()
	f, e := os.CreateTemp(filepath.Dir(path), ".lite-export-")
	must(e)
	defer os.Remove(f.Name())
	defer f.Close()
	hash := sha256.New()
	w := io.MultiWriter(f, hash)
	emit := func(row moveRow) {
		b := encode(row)
		requireLocal(len(b) <= moveLimit, "单条记录超过迁移限制")
		_, e := w.Write(append(b, '\n'))
		must(e)
	}
	emit(moveRow{Type: "lite-move-1"})
	root, e := os.OpenRoot(a.ws)
	must(e)
	defer root.Close()
	for _, prefix := range []string{"", "memory/"} {
		st, e := os.Lstat(filepath.Join(a.ws, prefix))
		must(e)
		requireLocal(st.IsDir(), "工作区不能为软链接")
		entries, e := os.ReadDir(a.ws + prefix)
		must(e)
		for _, ent := range entries {
			name := prefix + ent.Name()
			if !moveDoc(name) {
				continue
			}
			file, e := regular(root, name)
			must(e)
			b, e := io.ReadAll(io.LimitReader(file, moveLimit+1))
			file.Close()
			must(e)
			requireLocal(len(b) <= moveLimit, "文件超过迁移限制")
			emit(moveRow{Type: "doc", Key: name, Value: clean(string(b))})
		}
	}
	rows, e := a.db.Query("select k,v from kv")
	must(e)
	defer rows.Close()
	for rows.Next() {
		var k, v string
		must(rows.Scan(&k, &v))
		if movePref(k) {
			emit(moveRow{Type: "pref", Key: k, Value: clean(v)})
		}
	}
	must(rows.Err())
	rows, e = a.db.Query("select t.id,t.s,t.body,coalesce(x.at,0) from turns t left join session_activity x on x.s=t.s order by t.id")
	must(e)
	defer rows.Close()
	for rows.Next() {
		row := moveRow{Type: "turn"}
		var raw string
		must(rows.Scan(&row.ID, &row.Key, &raw, &row.At))
		row.Turn = publicTurn(raw, clean)
		if len(row.Turn) > 0 {
			emit(row)
		}
	}
	must(rows.Err())
	rows, e = a.db.Query("select id,route,kind,body,due,clock,model,last,state from timers")
	must(e)
	defer rows.Close()
	for rows.Next() {
		var tm savedTimer
		r := moveRow{Type: "timer", Timer: &tm}
		must(rows.Scan(&r.ID, &r.Key, &tm.Kind, &tm.Body, &r.At, &tm.Clock, &tm.Model, &tm.Last, &tm.State))
		tm.Body = clean(tm.Body)
		emit(r)
	}
	must(rows.Err())
	_, e = fmt.Fprintf(f, "end %x\n", hash.Sum(nil))
	must(e)
	must(f.Sync())
	must(f.Close())
	must(newFile(f.Name(), path))
}
func exchangeDirs(dir, other string) {
	must(unix.Renameat2(unix.AT_FDCWD, dir, unix.AT_FDCWD, other, unix.RENAME_EXCHANGE))
	must(syncDir(filepath.Dir(dir)))
}
func restoreMove(dir, path string) {
	entries, e := os.ReadDir(dir)
	must(e)
	requireLocal(len(entries) == 0, "只允许恢复到空数据目录，未覆盖现有内容。")
	f, e := os.Open(path)
	must(e)
	defer f.Close()
	st, e := f.Stat()
	must(e)
	requireLocal(st.Mode().IsRegular(), "需要普通文件")
	tmp, e := os.MkdirTemp(filepath.Dir(dir), ".lite-restore-")
	must(e)
	defer os.RemoveAll(tmp)
	a := open(tmp)
	defer a.db.Close()
	tx, e := a.db.Begin()
	must(e)
	defer tx.Rollback()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 65536), moveLimit+2)
	hash := sha256.New()
	first, end := true, false
	for scanner.Scan() {
		line := scanner.Bytes()
		requireLocal(!end, "迁移包尾部异常")
		if strings.HasPrefix(string(line), "end ") {
			requireLocal(!first && string(line) == fmt.Sprintf("end %x", hash.Sum(nil)), "迁移包校验失败")
			end = true
			continue
		}
		hash.Write(line)
		hash.Write([]byte{'\n'})
		var row moveRow
		must(json.Unmarshal(line, &row))
		if first {
			requireLocal(row.Type == "lite-move-1", "不支持该迁移包")
			first = false
			continue
		}
		switch row.Type {
		case "doc":
			requireLocal(moveDoc(row.Key), "不允许恢复此路径")
			save(a.ws+row.Key, []byte(row.Value))
		case "pref":
			requireLocal(movePref(row.Key), "不允许恢复该授权")
			if strings.HasPrefix(row.Key, "timer-zone:") {
				_, e = time.LoadLocation(row.Value)
				must(e)
			}
			_, e = tx.Exec("insert into kv values(?,?)", row.Key, row.Value)
			must(e)
		case "turn":
			for _, m := range row.Turn {
				requireLocal((m.Role == "user" || m.Role == "assistant") && m.Call == "" && len(m.Calls) == 0 && m.Reason == "", "不恢复工具请求")
			}
			_, e = tx.Exec("insert into turns values(?,?,?)", row.ID, row.Key, string(encode(row.Turn)))
			must(e)
			_, e = tx.Exec("replace into session_activity values(?,?)", row.Key, row.At)
			must(e)
		case "timer":
			tm := row.Timer
			requireLocal(tm != nil && telegram(row.Key) && tm.State != "执行中", "任务不完整")
			_, e = tx.Exec("insert into timers(id,route,kind,body,due,clock,model,last,state) values(?,?,?,?,?,?,?,?,?)", row.ID, row.Key, tm.Kind, tm.Body, row.At, tm.Clock, tm.Model, tm.Last, tm.State)
			must(e)
		default:
			panic(localIssue("不支持该记录"))
		}
	}
	must(scanner.Err())
	requireLocal(end, "迁移包不完整")
	must(tx.Commit())
	must(checkDB(a.db))
	must(a.db.Close())
	must(syncDir(tmp))
	entries, e = os.ReadDir(dir)
	must(e)
	requireLocal(len(entries) == 0, "目录已有内容")
	exchangeDirs(dir, tmp)
}
