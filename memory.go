package main

import (
	"errors"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"strings"
)

func (a *app) edit(old, next string) string {
	text, err := a.editMemory(old, next)
	if err != nil {
		return err.Error()
	}
	return text
}
func (a *app) editMemory(old, next string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.ws + "MEMORY.md"
	prev := a.dir + "backups/previous"
	conflict := "手改冲突，未覆盖。"
	data, err := os.ReadFile(p)
	if err != nil || string(data) != old {
		return conflict, nil
	}
	// Prepare an independent backup before the exchange. Keep the displaced file on uncertainty.
	if saveAtomic(prev, data) != nil {
		return "", errBackup
	}
	tmp := a.dir + "backups/candidate-" + randomID()
	if saveAtomic(tmp, []byte(next)) != nil {
		return "", errWrite
	}
	swap := func() error { return unix.Renameat2(unix.AT_FDCWD, tmp, unix.AT_FDCWD, p, unix.RENAME_EXCHANGE) }
	if swap() != nil {
		os.Remove(tmp)
		return "", errWrite
	}
	displaced, err := os.ReadFile(tmp)
	if err != nil || string(displaced) != old {
		if current, e := os.ReadFile(p); e == nil && string(current) == next && swap() == nil {
			os.Remove(tmp)
			return conflict, nil
		}
		return "", errors.New("记忆写入状态待核实，已保留候选文件")
	}
	if os.Rename(tmp, prev) != nil || saveAtomic(a.dir+"backups/version", []byte(next)) != nil {
		return "", errors.New("记忆已写入，备份整理失败，请核实")
	}
	return "记忆已更新，不改变聊天历史。", nil
}
func (a *app) search(q string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	q = strings.TrimSpace(q)
	if q == "" {
		return ""
	}
	files, e := filepath.Glob(a.ws + "memory/????-??-??.md")
	must(e)
	tx, e := a.db.Begin()
	must(e)
	defer tx.Rollback()
	_, e = tx.Exec(`create virtual table if not exists idx using fts5(path unindexed,line,tokenize='trigram');delete from idx;`)
	if e != nil && strings.Contains(e.Error(), "no such module: fts5") {
		_, e = tx.Exec("create table if not exists idx(path text,line text);delete from idx;")
	}
	must(e)
	for _, p := range append(files, a.ws+"MEMORY.md") {
		st, e := os.Lstat(p)
		if e != nil || !st.Mode().IsRegular() {
			continue
		}
		for _, l := range strings.Split(read(p), "\n") {
			if l != "" {
				_, e = tx.Exec("insert into idx values(?,?)", filepath.Base(p), l)
				must(e)
			}
		}
	}
	rows, e := tx.Query("select path,line from idx where line like ? and instr(line,?)>0 order by rowid desc", "%"+q+"%", q)
	must(e)
	var out strings.Builder
	for rows.Next() {
		var p, l string
		must(rows.Scan(&p, &l))
		out.WriteString(p + ": " + l + "\n")
	}
	must(rows.Err())
	must(rows.Close())
	must(tx.Commit())
	return out.String()
}
