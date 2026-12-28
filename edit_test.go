package main

import (
	"strings"
	"testing"
)

func TestEdit(t *testing.T) {
	a := fixture(t)
	p := a.ws + "MEMORY.md"
	prev := read(p)
	check(t, strings.Contains(a.edit(prev, "blue"), "已更新") && a.search("blue") != "")
	save(p, []byte("manual"))
	check(t, strings.Contains(a.edit("blue", prev), "冲突") && read(p) == "manual")
}
