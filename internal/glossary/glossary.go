package glossary

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/language"
)

type Term struct {
	ID        string            `json:"id"`
	Names     map[string]string `json:"names"`
	EntityRef string            `json:"entity_ref"`
	Policy    string            `json:"policy"`
	Context   string            `json:"context"`
	Slang     Aliases           `json:"slang"`
	Source    string            `json:"source,omitempty"`
	Glossary  string            `json:"glossary,omitempty"`
}

type Snapshot struct {
	scopes   map[string][]Term
	Revision string
}

// Load constructs a completely independent snapshot, including deletions.
func Load(paths map[string]string) (*Snapshot, error) {
	s := &Snapshot{scopes: map[string][]Term{}}
	hash := sha256.New()
	// Storage previously materialized implicit shared/override views. A new
	// namespace prevents reusing those immutable generations after migration.
	hash.Write([]byte("glossary-isolated-aliases-v3\n"))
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
	if len(languages) == 0 {
		return nil, fmt.Errorf("record 1: at least one language column is required")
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
				term.Slang = SplitAliases(value)
			}
		}
		if len(term.Names) == 0 {
			return nil, fmt.Errorf("record %d: at least one translated name is required", record)
		}
		if term.Policy != "prefer" && term.Policy != "preserve" {
			return nil, fmt.Errorf("record %d column policy: expected prefer or preserve", record)
		}
		if term.ID == "" {
			term.ID = automaticID(term)
			if ids[term.ID] {
				return nil, fmt.Errorf("record %d: duplicate glossary entry", record)
			}
		} else if ids[term.ID] {
			return nil, fmt.Errorf("record %d column id: must be unique when supplied", record)
		}
		ids[term.ID] = true
		terms = append(terms, term)
	}
	return terms, nil
}

// IDs are storage identities, not user-maintained row numbers. JSON sorts map
// keys, so language-column order and CSV-row order do not affect the result.
// Hash the entire parsed entry to keep homonyms with different sense context
// distinct. IDs never override entries in another glossary.
func automaticID(term Term) string {
	term.ID = ""
	aliases := append([]string{}, term.Slang...)
	sort.Strings(aliases)
	// Keep historical IDs for unchanged zero/single-alias rows. Canonicalize
	// lists for identity so alias order/spacing cannot manufacture duplicates.
	type plain Term
	data, _ := json.Marshal(struct {
		plain
		Slang string `json:"slang"`
	}{plain(term), strings.Join(aliases, ", ")})
	sum := sha256.Sum256(append([]byte("glossary-auto-id-v1\x00"), data...))
	return "auto-" + hex.EncodeToString(sum[:])
}

// ForScope returns exactly one glossary, with no implicit scopes or overrides.
func (s *Snapshot) ForScope(scope string) []Term {
	return s.ForScopes([]string{scope})
}

// NormalizeScopes returns an owned canonical set. Ordering grants no priority.
func NormalizeScopes(scopes []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		if !seen[scope] {
			seen[scope] = true
			out = append(out, scope)
		}
	}
	sort.Strings(out)
	return out
}

// ForScopes returns independent records and owned maps from exactly this set.
// Identical IDs/contents in different glossaries are intentionally preserved.
func (s *Snapshot) ForScopes(scopes []string) []Term {
	out := []Term{}
	for _, scope := range NormalizeScopes(scopes) {
		for _, term := range s.scopes[scope] {
			names := map[string]string{}
			for lang, value := range term.Names {
				names[lang] = value
			}
			term.Names = names
			term.Slang = append(Aliases{}, term.Slang...)
			term.Glossary = scope
			out = append(out, term)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Glossary != out[j].Glossary {
			return out[i].Glossary < out[j].Glossary
		}
		return out[i].ID < out[j].ID
	})
	return out
}
