package termbase

import (
	"context"
	"sort"
	"strings"
	"unicode"

	"eve-tran/internal/glossary"
	"golang.org/x/text/unicode/norm"
)

type Entry struct {
	Term  glossary.Term `json:"term"`
	Table string        `json:"source_table"`
}

type surface struct {
	text    string
	runes   []rune
	entries []int
}

type node struct {
	next  map[rune]int
	fail  int
	out   []int
	depth int
}

// Index is immutable after construction and safe to share between requests.
// A public SDE index is shared, while each scope gets its own glossary index.
type Index struct {
	entries    []Entry
	surfaces   []surface
	nodes      []node
	characters map[rune][]int
	english    map[string][]int
}

func Normalize(s string) string { return strings.ToLower(norm.NFKC.String(s)) }

func New(ctx context.Context, entries []Entry) (*Index, error) {
	index := &Index{nodes: []node{{next: map[rune]int{}}}, characters: map[rune][]int{}, english: map[string][]int{}}
	aliases := map[string][]int{}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Own maps: neither a caller nor a request can mutate the snapshot.
		copyEntry := entry
		copyEntry.Term.Names = map[string]string{}
		for lang, name := range entry.Term.Names {
			copyEntry.Term.Names[lang] = name
		}
		id := len(index.entries)
		index.entries = append(index.entries, copyEntry)
		seen := map[string]bool{}
		for _, value := range append(values(entry.Term.Names), entry.Term.Slang) {
			value = Normalize(strings.TrimSpace(value))
			if value != "" && !seen[value] {
				aliases[value] = append(aliases[value], id)
				seen[value] = true
			}
		}
		if en := Normalize(strings.TrimSpace(entry.Term.Names["en"])); en != "" {
			index.english[en] = append(index.english[en], id)
		}
	}
	keys := make([]string, 0, len(aliases))
	for key := range aliases {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, text := range keys {
		id := len(index.surfaces)
		runes := []rune(text)
		index.surfaces = append(index.surfaces, surface{text, runes, aliases[text]})
		current := 0
		seen := map[rune]bool{}
		for _, r := range runes {
			if !seen[r] && unicode.IsLetter(r) {
				index.characters[r] = append(index.characters[r], id)
				seen[r] = true
			}
			next, ok := index.nodes[current].next[r]
			if !ok {
				next = len(index.nodes)
				index.nodes = append(index.nodes, node{next: map[rune]int{}, depth: index.nodes[current].depth + 1})
				index.nodes[current].next[r] = next
			}
			current = next
		}
		index.nodes[current].out = append(index.nodes[current].out, id)
	}
	// Aho–Corasick failure links: scan every mention regardless of input length.
	queue := []int{}
	for _, child := range index.nodes[0].next {
		queue = append(queue, child)
	}
	for head := 0; head < len(queue); head++ {
		parent := queue[head]
		for r, child := range index.nodes[parent].next {
			failure := index.nodes[parent].fail
			for failure != 0 && index.nodes[failure].next[r] == 0 {
				failure = index.nodes[failure].fail
			}
			if next := index.nodes[failure].next[r]; next != child {
				index.nodes[child].fail = next
			}
			index.nodes[child].out = append(index.nodes[child].out, index.nodes[index.nodes[child].fail].out...)
			queue = append(queue, child)
		}
	}
	return index, nil
}

func values(names map[string]string) []string {
	out := make([]string, 0, len(names))
	for _, name := range names {
		out = append(out, name)
	}
	return out
}

func (i *Index) Len() int {
	if i == nil {
		return 0
	}
	return len(i.entries)
}

func cjk(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}
func word(r rune) bool { return (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_') && !cjk(r) }
func boundary(text []rune, start, end int) bool {
	return !(word(text[start]) && start > 0 && word(text[start-1])) &&
		!(word(text[end-1]) && end < len(text) && word(text[end]))
}

type evidence struct {
	index  *Index
	entry  int
	score  float64
	name   string
	method string
}

type hit struct {
	start, end int
	method     string
	candidates []evidence
}

func (i *Index) exact(ctx context.Context, text []rune, o Options) ([]hit, error) {
	hits := []hit{}
	state := 0
	for end, r := range text {
		if end%256 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		for state != 0 && i.nodes[state].next[r] == 0 {
			state = i.nodes[state].fail
		}
		state = i.nodes[state].next[r]
		for _, sid := range i.nodes[state].out {
			s := i.surfaces[sid]
			start := end + 1 - len(s.runes)
			if len(s.runes) < o.MinRunes && len(s.runes) != len(text) {
				continue
			}
			if !boundary(text, start, end+1) {
				continue
			}
			h := hit{start: start, end: end + 1, method: "exact"}
			for _, entry := range s.entries {
				h.candidates = append(h.candidates, evidence{i, entry, 1, s.text, "exact"})
			}
			hits = append(hits, h)
		}
	}
	return hits, nil
}

// editDistance uses Unicode runes, not UTF-8 byte distance.
func editDistance(a, b []rune, maxEdits int) int {
	if len(a)-len(b) > maxEdits || len(b)-len(a) > maxEdits {
		return maxEdits + 1
	}
	previous := make([]int, len(b)+1)
	for j := range previous {
		previous[j] = j
	}
	current := make([]int, len(b)+1)
	for x, r := range a {
		current[0] = x + 1
		best := current[0]
		for y, s := range b {
			cost := 0
			if r != s {
				cost = 1
			}
			current[y+1] = min(previous[y+1]+1, current[y]+1, previous[y]+cost)
			best = min(best, current[y+1])
		}
		if best > maxEdits {
			return maxEdits + 1
		}
		previous, current = current, previous
	}
	return previous[len(b)]
}
