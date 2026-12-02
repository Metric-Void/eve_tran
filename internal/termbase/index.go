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
	first, count, fail uint32
	out                []int
}
type edge struct {
	character rune
	target    uint32
}
type buildNode struct {
	next map[rune]int
	fail int
	out  []int
}

// Index is immutable after construction and safe to share between requests.
// A public SDE index is shared, while each scope gets its own glossary index.
type Index struct {
	entries     []Entry
	surfaces    []surface
	nodes       []node
	edges       []edge
	characters  map[rune][]int
	equivalents map[string][]int
}

func Normalize(s string) string { return strings.ToLower(norm.NFKC.String(s)) }

func New(ctx context.Context, entries []Entry) (*Index, error) {
	index := &Index{characters: map[rune][]int{}, equivalents: map[string][]int{}}
	builder := []buildNode{{next: map[rune]int{}}}
	aliases := map[string][]int{}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Own maps: neither a caller nor a request can mutate the snapshot.
		copyEntry := entry
		copyEntry.Term.Names = map[string]string{}
		copyEntry.Term.Slang = append(glossary.Aliases{}, entry.Term.Slang...)
		for lang, name := range entry.Term.Names {
			copyEntry.Term.Names[lang] = name
		}
		id := len(index.entries)
		index.entries = append(index.entries, copyEntry)
		seen := map[string]bool{}
		for _, value := range append(values(entry.Term.Names), entry.Term.Slang...) {
			value = Normalize(strings.TrimSpace(value))
			if value != "" && !seen[value] {
				aliases[value] = append(aliases[value], id)
				seen[value] = true
			}
		}
		for lang, name := range entry.Term.Names {
			if normalized := Normalize(strings.TrimSpace(name)); normalized != "" {
				key := lang + "\x00" + normalized
				index.equivalents[key] = append(index.equivalents[key], id)
			}
		}
	}
	keys := make([]string, 0, len(aliases))
	for key := range aliases {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for position, text := range keys {
		if position%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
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
			next, ok := builder[current].next[r]
			if !ok {
				next = len(builder)
				builder = append(builder, buildNode{next: map[rune]int{}})
				builder[current].next[r] = next
			}
			current = next
		}
		builder[current].out = append(builder[current].out, id)
	}
	// Aho–Corasick failure links: scan every mention regardless of input length.
	queue := []int{}
	for _, child := range builder[0].next {
		queue = append(queue, child)
	}
	for head := 0; head < len(queue); head++ {
		if head%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		parent := queue[head]
		for r, child := range builder[parent].next {
			failure := builder[parent].fail
			for failure != 0 && builder[failure].next[r] == 0 {
				failure = builder[failure].fail
			}
			if next := builder[failure].next[r]; next != child {
				builder[child].fail = next
			}
			builder[child].out = append(builder[child].out, builder[builder[child].fail].out...)
			queue = append(queue, child)
		}
	}
	// Freeze sparse transitions into compact sorted arrays. Millions of tiny
	// maps are useful while building but waste substantial memory after startup.
	index.nodes = make([]node, len(builder))
	index.edges = make([]edge, 0, len(builder)-1)
	for id, b := range builder {
		if id%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		index.nodes[id] = node{first: uint32(len(index.edges)), count: uint32(len(b.next)), fail: uint32(b.fail), out: b.out}
		chars := make([]rune, 0, len(b.next))
		for r := range b.next {
			chars = append(chars, r)
		}
		sort.Slice(chars, func(a, b int) bool { return chars[a] < chars[b] })
		for _, r := range chars {
			index.edges = append(index.edges, edge{r, uint32(b.next[r])})
		}
	}
	return index, nil
}

func (i *Index) transition(state int, r rune) int {
	n := i.nodes[state]
	edges := i.edges[n.first : n.first+n.count]
	at := sort.Search(len(edges), func(at int) bool { return edges[at].character >= r })
	if at < len(edges) && edges[at].character == r {
		return int(edges[at].target)
	}
	return 0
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
		for state != 0 && i.transition(state, r) == 0 {
			state = int(i.nodes[state].fail)
		}
		state = i.transition(state, r)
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
