// Package difflib is a port of Python's difflib.unified_diff (SequenceMatcher with autojunk) so dry-run diffs match the reference.
package difflib

import (
	"fmt"
	"sort"
	"strings"
)

type match struct{ a, b, size int }

type opcode struct {
	tag            string
	i1, i2, j1, j2 int
}

type matcher struct {
	a, b []string
	b2j  map[string][]int
}

func newMatcher(a, b []string) *matcher {
	m := &matcher{a: a, b: b, b2j: map[string][]int{}}
	for i, e := range b {
		m.b2j[e] = append(m.b2j[e], i)
	}
	if n := len(b); n >= 200 { // autojunk: drop elements that occur in more than 1% of b
		ntest := n/100 + 1
		for e, idx := range m.b2j {
			if len(idx) > ntest {
				delete(m.b2j, e)
			}
		}
	}
	return m
}

func (m *matcher) longest(alo, ahi, blo, bhi int) match {
	besti, bestj, bestsize := alo, blo, 0
	j2len := map[int]int{}
	for i := alo; i < ahi; i++ {
		newj2len := map[int]int{}
		for _, j := range m.b2j[m.a[i]] {
			if j < blo {
				continue
			}
			if j >= bhi {
				break
			}
			k := j2len[j-1] + 1
			newj2len[j] = k
			if k > bestsize {
				besti, bestj, bestsize = i-k+1, j-k+1, k
			}
		}
		j2len = newj2len
	}
	for besti > alo && bestj > blo && m.a[besti-1] == m.b[bestj-1] {
		besti, bestj, bestsize = besti-1, bestj-1, bestsize+1
	}
	for besti+bestsize < ahi && bestj+bestsize < bhi && m.a[besti+bestsize] == m.b[bestj+bestsize] {
		bestsize++
	}
	return match{besti, bestj, bestsize}
}

func (m *matcher) blocks() []match {
	la, lb := len(m.a), len(m.b)
	type rng struct{ alo, ahi, blo, bhi int }
	queue := []rng{{0, la, 0, lb}}
	var found []match
	for len(queue) > 0 {
		q := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		x := m.longest(q.alo, q.ahi, q.blo, q.bhi)
		if x.size > 0 {
			found = append(found, x)
			if q.alo < x.a && q.blo < x.b {
				queue = append(queue, rng{q.alo, x.a, q.blo, x.b})
			}
			if x.a+x.size < q.ahi && x.b+x.size < q.bhi {
				queue = append(queue, rng{x.a + x.size, q.ahi, x.b + x.size, q.bhi})
			}
		}
	}
	sort.Slice(found, func(i, j int) bool {
		if found[i].a != found[j].a {
			return found[i].a < found[j].a
		}
		if found[i].b != found[j].b {
			return found[i].b < found[j].b
		}
		return found[i].size < found[j].size
	})
	var out []match
	var cur match
	have := false
	for _, f := range found {
		if have && cur.a+cur.size == f.a && cur.b+cur.size == f.b {
			cur.size += f.size
			continue
		}
		if have {
			out = append(out, cur)
		}
		cur, have = f, true
	}
	if have && cur.size > 0 {
		out = append(out, cur)
	}
	return append(out, match{la, lb, 0})
}

func (m *matcher) opcodes() []opcode {
	i, j := 0, 0
	var out []opcode
	for _, mb := range m.blocks() {
		tag := ""
		switch {
		case i < mb.a && j < mb.b:
			tag = "replace"
		case i < mb.a:
			tag = "delete"
		case j < mb.b:
			tag = "insert"
		}
		if tag != "" {
			out = append(out, opcode{tag, i, mb.a, j, mb.b})
		}
		i, j = mb.a+mb.size, mb.b+mb.size
		if mb.size > 0 {
			out = append(out, opcode{"equal", mb.a, i, mb.b, j})
		}
	}
	return out
}

func (m *matcher) grouped(n int) [][]opcode {
	codes := m.opcodes()
	if len(codes) == 0 {
		codes = []opcode{{"equal", 0, 1, 0, 1}}
	}
	if c := codes[0]; c.tag == "equal" {
		codes[0] = opcode{c.tag, max(c.i1, c.i2-n), c.i2, max(c.j1, c.j2-n), c.j2}
	}
	if c := codes[len(codes)-1]; c.tag == "equal" {
		codes[len(codes)-1] = opcode{c.tag, c.i1, min(c.i2, c.i1+n), c.j1, min(c.j2, c.j1+n)}
	}
	nn := n + n
	var groups [][]opcode
	var group []opcode
	for _, c := range codes {
		if c.tag == "equal" && c.i2-c.i1 > nn {
			group = append(group, opcode{c.tag, c.i1, min(c.i2, c.i1+n), c.j1, min(c.j2, c.j1+n)})
			groups = append(groups, group)
			group = nil
			c.i1, c.j1 = max(c.i1, c.i2-n), max(c.j1, c.j2-n)
		}
		group = append(group, c)
	}
	if len(group) > 0 && !(len(group) == 1 && group[0].tag == "equal") {
		groups = append(groups, group)
	}
	return groups
}

func rangeUnified(start, stop int) string {
	beginning, length := start+1, stop-start
	if length == 1 {
		return fmt.Sprint(beginning)
	}
	if length == 0 {
		beginning--
	}
	return fmt.Sprintf("%d,%d", beginning, length)
}

// SplitLines is str.splitlines(True) for text that only contains \n, \r\n and \r line ends (what config files use).
func SplitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\n':
			out = append(out, s[start:i+1])
			start = i + 1
		case '\r':
			if i+1 < len(s) && s[i+1] == '\n' {
				i++
			}
			out = append(out, s[start:i+1])
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

// Unified is "".join(difflib.unified_diff(a, b, fromfile, tofile)) with three lines of context.
func Unified(a, b []string, fromfile, tofile string) string {
	var sb strings.Builder
	started := false
	for _, g := range newMatcher(a, b).grouped(3) {
		if !started {
			started = true
			sb.WriteString("--- " + fromfile + "\n+++ " + tofile + "\n")
		}
		first, last := g[0], g[len(g)-1]
		sb.WriteString("@@ -" + rangeUnified(first.i1, last.i2) + " +" + rangeUnified(first.j1, last.j2) + " @@\n")
		for _, c := range g {
			if c.tag == "equal" {
				for _, l := range a[c.i1:c.i2] {
					sb.WriteString(" " + l)
				}
				continue
			}
			if c.tag == "replace" || c.tag == "delete" {
				for _, l := range a[c.i1:c.i2] {
					sb.WriteString("-" + l)
				}
			}
			if c.tag == "replace" || c.tag == "insert" {
				for _, l := range b[c.j1:c.j2] {
					sb.WriteString("+" + l)
				}
			}
		}
	}
	return sb.String()
}
