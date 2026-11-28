package glossary

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/language"
	"golang.org/x/text/unicode/norm"
)

type Term struct {
	ID        string            `json:"id"`
	Names     map[string]string `json:"names"`
	EntityRef string            `json:"entity_ref"`
	Policy    string            `json:"policy"`
	Context   string            `json:"context"`
	Slang     string            `json:"slang"`
	Source    string            `json:"source,omitempty"`
}

type Snapshot struct {
	scopes   map[string][]Term
	Revision string
}

// Load constructs a completely independent snapshot, including deletions.
func Load(paths map[string]string) (*Snapshot, error) {
	s := &Snapshot{scopes: map[string][]Term{}}
	hash := sha256.New()
	scopes := make([]string, 0, len(paths))
	for scope := range paths {
		scopes = append(scopes, scope)
	}
	sort.Strings(scopes)
	for _, scope := range scopes {
		data, err := readFile(paths[scope])
		if err != nil {
			return nil, err
		}
		terms, err := Parse(bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", paths[scope], err)
		}
		s.scopes[scope] = terms
		fmt.Fprintf(hash, "%d:%s:%d:", len(scope), scope, len(data))
		hash.Write(data)
	}
	s.Revision = hex.EncodeToString(hash.Sum(nil))
	return s, nil
}

func readFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open glossary %s: %w", path, err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, (8<<20)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > 8<<20 {
		return nil, fmt.Errorf("glossary %s exceeds 8 MiB", path)
	}
	return data, nil
}

func Parse(input io.Reader) ([]Term, error) {
	buf := bufio.NewReader(input)
	if bom, _ := buf.Peek(3); bytes.Equal(bom, []byte{0xef, 0xbb, 0xbf}) {
		_, _ = buf.Discard(3)
	}
	r := csv.NewReader(buf)
	headers, err := r.Read()
	if err != nil {
		return nil, fmt.Errorf("record 1: read header: %w", err)
	}
	seen, languages := map[string]bool{}, map[int]string{}
	for i, header := range headers {
		if header == "" || seen[header] || strings.TrimSpace(header) != header {
			return nil, fmt.Errorf("record 1 column %d: empty, duplicate, or padded header", i+1)
		}
		seen[header] = true
		switch header {
		case "id", "entity_ref", "policy", "context", "slang":
		default:
			tag, err := language.Parse(header)
			if err != nil || tag == language.Und || strings.Contains(header, "_") {
				return nil, fmt.Errorf("record 1 column %q: expected metadata field or language tag", header)
			}
			canonical := tag.String()
			for _, existing := range languages {
				if existing == canonical {
					return nil, fmt.Errorf("record 1 column %q: duplicate language", header)
				}
			}
			languages[i] = canonical
		}
	}
	if !seen["id"] || len(languages) == 0 {
		return nil, fmt.Errorf("record 1: id and at least one language column are required")
	}
	var terms []Term
	ids := map[string]bool{}
	for record := 2; ; record++ {
		row, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("record %d: %w", record, err)
		}
		term := Term{Names: map[string]string{}, Policy: "prefer"}
		for i, value := range row {
			if !utf8.ValidString(value) || strings.ContainsAny(value, "\r\n\x00") {
				return nil, fmt.Errorf("record %d column %q: expected single-line UTF-8 text", record, headers[i])
			}
			if len(value) > 4096 {
				return nil, fmt.Errorf("record %d column %q: exceeds 4096 bytes", record, headers[i])
			}
			value = strings.TrimSpace(value)
			if lang, ok := languages[i]; ok {
				if value != "" {
					term.Names[lang] = value
				}
				continue
			}
			switch headers[i] {
			case "id":
				term.ID = value
			case "entity_ref":
				term.EntityRef = value
			case "policy":
				if value != "" {
					term.Policy = value
				}
			case "context":
				term.Context = value
			case "slang":
				term.Slang = value
			}
		}
		if term.ID == "" || ids[term.ID] {
			return nil, fmt.Errorf("record %d column id: must be nonempty and unique", record)
		}
		if len(term.Names) == 0 {
			return nil, fmt.Errorf("record %d: at least one translated name is required", record)
		}
		if term.Policy != "prefer" && term.Policy != "preserve" {
			return nil, fmt.Errorf("record %d column policy: expected prefer or preserve", record)
		}
		ids[term.ID] = true
		terms = append(terms, term)
	}
	return terms, nil
}

// ForScope returns copies: callers cannot mutate the shared request snapshot.
func (s *Snapshot) ForScope(scope string) []Term {
	byID := map[string]Term{}
	merge := func(terms []Term) {
		for _, term := range terms {
			if term.Slang == "" {
				term.Slang = byID[term.ID].Slang
			}
			names := map[string]string{}
			for lang, value := range byID[term.ID].Names {
				names[lang] = value
			}
			for lang, value := range term.Names {
				names[lang] = value
			}
			term.Names = names
			byID[term.ID] = term
		}
	}
	merge(s.scopes["shared"])
	if scope != "shared" {
		merge(s.scopes[scope])
	}
	out := make([]Term, 0, len(byID))
	for _, term := range byID {
		out = append(out, term)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

type SurfaceMatch struct {
	Score       int
	NameLength  int
	RelaxedBase string
}

// MatchSurface finds terminology mentions without treating arbitrary CJK
// unigrams as entities. EVE's class suffixes 级/舰 may be omitted in player
// shorthand; exact longer names always outrank these relaxed base mentions.
func MatchSurface(query string, term Term) SurfaceMatch {
	query = normalize(query)
	match := SurfaceMatch{NameLength: 1000000}
	for _, name := range term.Names {
		match.NameLength = min(match.NameLength, utf8.RuneCountInString(name))
	}
	for _, name := range term.Names {
		candidate := normalize(name)
		match = betterSurface(match, surfaceCandidate(query, candidate, true))
	}
	if candidate := surfaceCandidate(query, normalize(term.Slang), false); candidate.Score > match.Score {
		candidate.NameLength = match.NameLength
		match = candidate
	}
	return match
}

func surfaceCandidate(query, name string, allowRelaxed bool) SurfaceMatch {
	if name == "" {
		return SurfaceMatch{}
	}
	length := utf8.RuneCountInString(name)
	if containsName(query, name) {
		// A single CJK character is not a useful anchor in a longer sentence.
		if length > 1 || normalize(strings.TrimSpace(query)) == name || !unicode.In([]rune(name)[0], unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
			return SurfaceMatch{Score: 1000000 + length}
		}
	}
	if allowRelaxed && length >= 3 {
		for _, suffix := range []string{"级", "舰"} {
			if boundary := strings.Index(name, suffix); boundary > 0 {
				base := name[:boundary]
				if utf8.RuneCountInString(base) >= 2 && containsName(query, base) {
					return SurfaceMatch{Score: utf8.RuneCountInString(base), RelaxedBase: base}
				}
			}
		}
	}
	return SurfaceMatch{}
}

func betterSurface(current, candidate SurfaceMatch) SurfaceMatch {
	if candidate.Score > current.Score ||
		(candidate.Score == current.Score && candidate.Score > 0 && utf8.RuneCountInString(candidate.RelaxedBase) > utf8.RuneCountInString(current.RelaxedBase)) {
		candidate.NameLength = current.NameLength
		return candidate
	}
	return current
}

// Search generates candidates, never automatic substitutions. Prefer exact and
// longer matches, then the shortest base entity for equivalent relaxed mentions.
func Search(terms []Term, query string, limit int) []Term {
	if limit <= 0 {
		return []Term{}
	}
	type hit struct {
		term  Term
		match SurfaceMatch
	}
	var hits []hit
	for _, term := range terms {
		if match := MatchSurface(query, term); match.Score > 0 {
			hits = append(hits, hit{term, match})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].match.Score != hits[j].match.Score {
			return hits[i].match.Score > hits[j].match.Score
		}
		if hits[i].match.NameLength != hits[j].match.NameLength {
			return hits[i].match.NameLength < hits[j].match.NameLength
		}
		return hits[i].term.ID < hits[j].term.ID
	})
	out := make([]Term, 0, min(limit, len(hits)))
	for i := 0; i < len(hits) && i < limit; i++ {
		out = append(out, hits[i].term)
	}
	return out
}

func normalize(s string) string { return strings.ToLower(norm.NFKC.String(s)) }

func containsName(text, name string) bool {
	if name == "" {
		return false
	}
	first, _ := utf8.DecodeRuneInString(name)
	last, _ := utf8.DecodeLastRuneInString(name)
	for offset := 0; offset <= len(text)-len(name); {
		found := strings.Index(text[offset:], name)
		if found < 0 {
			return false
		}
		start := offset + found
		end := start + len(name)
		before, after := rune(0), rune(0)
		if start > 0 {
			before, _ = utf8.DecodeLastRuneInString(text[:start])
		}
		if end < len(text) {
			after, _ = utf8.DecodeRuneInString(text[end:])
		}
		if !(wordRune(first) && wordRune(before)) && !(wordRune(last) && wordRune(after)) {
			return true
		}
		offset = start + 1
	}
	return false
}

func wordRune(r rune) bool {
	return (unicode.IsLetter(r) || unicode.IsNumber(r) || r == '_') &&
		!unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}
