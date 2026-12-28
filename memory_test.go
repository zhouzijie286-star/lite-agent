package main

import (
	"os"
	"strings"
	"testing"
)

func TestConflict(t *testing.T) {
	a := open(t.TempDir() + "/private")
	defer a.db.Close()
	p := a.ws + "MEMORY.md"
	old := read(p)
	save(p, []byte("manual"))
	a.edit(old, "wrong")
	check(t, read(p) == "manual")
	check(t, strings.Contains(a.search("manual"), "manual"))
	a.exec("drop table idx")
	check(t, a.search("manual") != "")
	must(os.Remove(p))
	check(t, a.search("manual") == "")
}
