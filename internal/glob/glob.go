// Package glob implements the case-sensitive subset of Python fnmatch used by router-mux.
package glob

import "strings"

// Match reports whether name matches pattern using *, ?, [seq], and [!seq].
func Match(name, pattern string) bool {
	type pair struct{ i, j int }
	memo := map[pair]bool{}
	seen := map[pair]bool{}
	var m func(int, int) bool
	m = func(i, j int) bool {
		k := pair{i, j}
		if seen[k] {
			return memo[k]
		}
		seen[k] = true
		ok := false
		if j == len(pattern) {
			ok = i == len(name)
		} else if pattern[j] == '*' {
			for n := i; n <= len(name); n++ {
				if m(n, j+1) {
					ok = true
					break
				}
			}
		} else if i < len(name) {
			switch pattern[j] {
			case '?':
				ok = m(i+1, j+1)
			case '[':
				end := j + 1
				for end < len(pattern) && pattern[end] != ']' {
					end++
				}
				if end == len(pattern) {
					ok = name[i] == '[' && m(i+1, j+1)
				} else {
					neg := false
					s := pattern[j+1 : end]
					if strings.HasPrefix(s, "!") {
						neg = true
						s = s[1:]
					}
					hit := false
					for x := 0; x < len(s); x++ {
						if x+2 < len(s) && s[x+1] == '-' {
							if name[i] >= s[x] && name[i] <= s[x+2] {
								hit = true
							}
							x += 2
						} else if name[i] == s[x] {
							hit = true
						}
					}
					if neg {
						hit = !hit
					}
					ok = hit && m(i+1, end+1)
				}
			default:
				ok = pattern[j] == name[i] && m(i+1, j+1)
			}
		}
		memo[k] = ok
		return ok
	}
	return m(0, 0)
}
