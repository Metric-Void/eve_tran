package termbase

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"unicode"

	"eve-tran/internal/debugtrace"
	"eve-tran/internal/failurelog"
	"eve-tran/internal/glossary"
)

type Candidate struct {
	Entry       Entry   `json:"entry"`
	Score       float64 `json:"score"`
	MatchedName string  `json:"matched_name"`
	Method      string  `json:"method"`
}
type Mention struct {
	Start      int         `json:"start_rune"`
	End        int         `json:"end_rune"`
	Text       string      `json:"text"`
	Candidates []Candidate `json:"candidates"`
}
type Result struct {
	MatchingText      string    `json:"matching_text"`
	Mentions          []Mention `json:"mentions"`
	Truncated         bool      `json:"truncated"`
	OmittedMentions   int       `json:"omitted_mentions"`
	OmittedCandidates int       `json:"omitted_candidates"`
	FuzzyComparisons  int       `json:"fuzzy_comparisons"`
	ShortenedContexts int       `json:"shortened_contexts"`
	Warnings          []string  `json:"warnings,omitempty"`
}
type Reranker interface {
	Rerank(context.Context, string, []glossary.Term, int) ([]glossary.Term, error)
}
type Engine struct {
	Public   *Index
	Glossary *Index
	Options  Options
	Reranker Reranker
}

// Storage IDs are only unique within a glossary, never a cross-glossary
// equivalence or override instruction.
func entryKey(e Entry) string { return e.Term.Source + "\x00" + e.Term.Glossary + "\x00" + e.Term.ID }
func (r Result) Terms() []glossary.Term {
	out := []glossary.Term{}
	seen := map[string]bool{}
	for _, m := range r.Mentions {
		for _, c := range m.Candidates {
			key := entryKey(c.Entry)
			if !seen[key] {
				seen[key] = true
				out = append(out, c.Entry.Term)
			}
		}
	}
	return out
}
func (e Engine) Search(ctx context.Context, query string, limit int) ([]glossary.Term, error) {
	if limit <= 0 {
		return []glossary.Term{}, nil
	}
	// Targeted tools use the same grouped algorithm but a caller-supplied cap.
	e.Options.MaxCandidates = min(e.Options.MaxCandidates, limit)
	r, err := e.Lookup(ctx, query)
	return r.Terms(), err
}

func overlaps(start, end int, hits []hit) bool {
	for _, h := range hits {
		if start < h.end && end > h.start {
			return true
		}
	}
	return false
}
func selectSpans(hits []hit) []hit {
	// Merge homonymous names from multiple authorized sources before resolving
	// overlapping spans. Never lose an alternative sense through map overwrite.
	bySpan := map[[2]int]int{}
	merged := []hit{}
	for _, h := range hits {
		key := [2]int{h.start, h.end}
		if at, ok := bySpan[key]; ok {
			merged[at].candidates = append(merged[at].candidates, h.candidates...)
		} else {
			bySpan[key] = len(merged)
			merged = append(merged, h)
		}
	}
	sort.SliceStable(merged, func(i, j int) bool {
		a, b := merged[i], merged[j]
		if a.candidates[0].score != b.candidates[0].score {
			return a.candidates[0].score > b.candidates[0].score
		}
		if a.end-a.start != b.end-b.start {
			return a.end-a.start > b.end-b.start
		}
		return a.start < b.start
	})
	selected := []hit{}
	for _, h := range merged {
		if !overlaps(h.start, h.end, selected) {
			selected = append(selected, h)
		}
	}
	sort.Slice(selected, func(i, j int) bool { return selected[i].start < selected[j].start })
	return selected
}

func (e Engine) Lookup(ctx context.Context, query string) (Result, error) {
	if err := e.Options.Validate(); err != nil {
		return Result{}, err
	}
	// Matching is performed on a normalized view. Output offsets refer to this
	// view, which is supplied explicitly in diagnostics; original text is intact.
	text := []rune(Normalize(query))
	result := Result{Mentions: []Mention{}, MatchingText: string(text)}
	if len(text) == 0 {
		return result, nil
	}
	indexes := []*Index{}
	if e.Glossary != nil {
		indexes = append(indexes, e.Glossary)
	}
	if e.Public != nil {
		indexes = append(indexes, e.Public)
	}
	exact := []hit{}
	for _, i := range indexes {
		options := e.Options
		if i == e.Glossary {
			// Explicit user-authored names may be shorter than the safe public
			// dictionary/fuzzy threshold. Word boundaries still apply.
			options.MinRunes = e.Options.MinGlossaryRunes
		}
		h, err := i.exact(ctx, text, options)
		if err != nil {
			return result, err
		}
		exact = append(exact, h...)
	}
	exact = selectSpans(exact)
	hits := append([]hit{}, exact...)
	if e.Options.Fuzzy {
		fuzzy := []hit{}
		for start := 0; start < len(text); start++ {
			if err := ctx.Err(); err != nil {
				return result, err
			}
			if !unicode.IsLetter(text[start]) || overlaps(start, start+1, exact) {
				continue
			}
			for end := start + 1; end <= len(text) && end-start <= e.Options.MaxSpanRunes; end++ {
				r := text[end-1]
				if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != ' ' && r != '-' && r != '\'' {
					break
				}
				if overlaps(start, end, exact) {
					break
				}
				if end-start < e.Options.MinRunes || !unicode.IsLetter(r) || !boundary(text, start, end) {
					continue
				}
				span := text[start:end]
				candidates := []evidence{}
				for _, i := range indexes {
					candidates = append(candidates, i.fuzzy(span, e.Options, &result)...)
					if result.FuzzyComparisons >= e.Options.MaxFuzzyComparisons {
						break
					}
				}
				if len(candidates) > 0 {
					sortEvidence(candidates)
					fuzzy = append(fuzzy, hit{start, end, "fuzzy", candidates})
				}
				if result.FuzzyComparisons >= e.Options.MaxFuzzyComparisons {
					break
				}
			}
			if result.FuzzyComparisons >= e.Options.MaxFuzzyComparisons {
				result.Truncated = true
				result.Warnings = append(result.Warnings, "dictionary_fuzzy_budget_exhausted")
				break
			}
		}
		hits = append(hits, selectSpans(fuzzy)...)
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].start < hits[j].start })
	for _, h := range hits {
		candidates := append([]evidence{}, h.candidates...)
		if e.Options.ExpandGlossary && e.Public != nil {
			for _, c := range h.candidates {
				entry := c.index.entries[c.entry]
				if entry.Term.Source == "sde" {
					continue
				}
				languages := make([]string, 0, len(entry.Term.Names))
				for lang := range entry.Term.Names {
					languages = append(languages, lang)
				}
				sort.Strings(languages)
				for _, lang := range languages {
					name := entry.Term.Names[lang]
					for _, id := range e.Public.equivalents[lang+"\x00"+Normalize(strings.TrimSpace(name))] {
						candidates = append(candidates, evidence{e.Public, id, c.score, name, "glossary_equivalent_name"})
					}
				}
			}
		}
		sortEvidence(candidates)
		mention := Mention{Start: h.start, End: h.end, Text: string(text[h.start:h.end]), Candidates: []Candidate{}}
		seen := map[string]bool{}
		for _, c := range candidates {
			entry := c.index.entries[c.entry]
			key := entryKey(entry)
			if seen[key] {
				continue
			}
			seen[key] = true
			// Request-owned maps/context prevent mutating the immutable index.
			copyEntry := entry
			copyEntry.Term.Names = map[string]string{}
			copyEntry.Term.Slang = append(glossary.Aliases{}, entry.Term.Slang...)
			for lang, name := range entry.Term.Names {
				copyEntry.Term.Names[lang] = name
			}
			runes := []rune(entry.Term.Context)
			copyEntry.Term.Context = string(runes[:min(len(runes), e.Options.MaxContextRunes)])
			mention.Candidates = append(mention.Candidates, Candidate{copyEntry, c.score, c.name, c.method})
		}
		kept := []Candidate{}
		for at, c := range mention.Candidates {
			if at < e.Options.CandidatesPerMention || c.Entry.Table == "glossary" {
				kept = append(kept, c)
			} else {
				result.OmittedCandidates++
			}
		}
		mention.Candidates = kept
		result.Mentions = append(result.Mentions, mention)
	}
	if e.Options.RerankAmbiguous && e.Reranker != nil {
		groups := 0
		for at, m := range result.Mentions {
			if len(m.Candidates) < 2 || groups >= e.Options.MaxRerankGroups {
				continue
			}
			docs := []glossary.Term{}
			byID := map[string]Candidate{}
			for _, c := range m.Candidates {
				docs = append(docs, c.Entry.Term)
				byID[entryKey(c.Entry)] = c
			}
			window := e.Options.RerankWindowRunes
			contextQuery := "Mention: " + m.Text + "\nContext: " + string(text[max(0, m.Start-window):min(len(text), m.End+window)])
			failurelog.Stage(ctx, "reranking")
			ranked, err := e.Reranker.Rerank(ctx, contextQuery, docs, len(docs))
			if err != nil {
				return result, err
			}
			failurelog.Stage(ctx, "retrieval")
			filtered := []Candidate{}
			returned := map[string]bool{}
			for _, doc := range ranked {
				key := entryKey(Entry{Term: doc})
				if c, ok := byID[key]; ok && !returned[key] {
					filtered = append(filtered, c)
					returned[key] = true
				}
			}
			// Reranking changes order, not authorization or candidate membership.
			for _, c := range m.Candidates {
				if key := entryKey(c.Entry); !returned[key] {
					filtered = append(filtered, c)
				}
			}
			result.Mentions[at].Candidates = filtered
			groups++
		}
	}
	result = e.budget(result)
	debugtrace.Add(ctx, "dictionary.matches", map[string]any{"normalized_source": string(text), "result": result})
	return result, nil
}

func sortEvidence(c []evidence) {
	sort.SliceStable(c, func(i, j int) bool {
		a, b := c[i], c[j]
		if a.score != b.score {
			return a.score > b.score
		}
		x, y := a.index.entries[a.entry], b.index.entries[b.entry]
		if x.Term.Source != y.Term.Source {
			return x.Term.Source != "sde"
		}
		if len([]rune(a.name)) != len([]rune(b.name)) {
			return len([]rune(a.name)) < len([]rune(b.name))
		}
		return entryKey(x) < entryKey(y)
	})
}

func (i *Index) fuzzy(span []rune, o Options, result *Result) []evidence {
	// A generic prefix completion is reliable for short abbreviations. A
	// character-overlap index supplies edit candidates only for longer spans.
	ids := map[int]int{}
	for _, r := range span {
		for _, sid := range i.characters[r] {
			ids[sid]++
		}
	}
	ordered := make([]int, 0, len(ids))
	for id := range ids {
		n := len(i.surfaces[id].runes)
		if n < len(span)-o.MaxEdits || float64(len(span))/float64(n) < o.MinPrefixRatio {
			continue
		}
		ordered = append(ordered, id)
	}
	sort.Slice(ordered, func(a, b int) bool {
		x, y := ordered[a], ordered[b]
		if ids[x] != ids[y] {
			return ids[x] > ids[y]
		}
		if len(i.surfaces[x].runes) != len(i.surfaces[y].runes) {
			return len(i.surfaces[x].runes) < len(i.surfaces[y].runes)
		}
		return i.surfaces[x].text < i.surfaces[y].text
	})
	out := []evidence{}
	for _, sid := range ordered[:min(len(ordered), o.MaxFuzzyCandidates)] {
		if result.FuzzyComparisons >= o.MaxFuzzyComparisons {
			break
		}
		result.FuzzyComparisons++
		s := i.surfaces[sid]
		score := 0.0
		method := "prefix"
		if strings.HasPrefix(s.text, string(span)) {
			score = 0.8 + 0.1*float64(len(span))/float64(len(s.runes))
		}
		ratio := float64(len(span)) / float64(len(s.runes))
		if len(span) >= o.MinSubsequenceRunes && ratio >= o.MinSubsequenceRatio && ratio <= 1 {
			at := 0
			for _, r := range s.runes {
				if at < len(span) && span[at] == r {
					at++
				}
			}
			if at == len(span) && 0.7+0.05*ratio > score {
				score = 0.7 + 0.05*ratio
				method = "subsequence"
			}
		}
		if len(span) >= o.MinEditRunes {
			distance := editDistance(span, s.runes, o.MaxEdits)
			similarity := 1 - float64(distance)/float64(max(len(span), len(s.runes)))
			if distance <= o.MaxEdits && similarity >= o.MinEditSimilarity && similarity > score {
				score = similarity
				method = "edit"
			}
		}
		if score > 0 {
			for _, entry := range s.entries {
				out = append(out, evidence{i, entry, score, s.text, method})
			}
		}
	}
	return out
}

func (e Engine) budget(r Result) Result {
	mentionLimit := min(e.Options.MaxMentions, e.Options.MaxCandidates)
	if len(r.Mentions) > mentionLimit {
		r.Truncated = true
		r.OmittedMentions = len(r.Mentions) - mentionLimit
		// Evenly sample positions rather than silently biasing toward the start.
		selected := make([]Mention, 0, mentionLimit)
		for at := 0; at < mentionLimit; at++ {
			selected = append(selected, r.Mentions[at*len(r.Mentions)/mentionLimit])
		}
		r.Mentions = selected
	}
	original := r.Mentions
	r.Mentions = make([]Mention, len(original))
	for at, m := range original {
		r.Mentions[at] = m
		r.Mentions[at].Candidates = []Candidate{}
	}
	entries, characters := 0, 0
	positions := make([][]int, len(original))
	reserve := func(at, depth int) {
		c := original[at].Candidates[depth]
		c.Entry.Term.Context = ""
		raw, _ := json.Marshal(c)
		size := len([]rune(string(raw)))
		if entries >= e.Options.MaxCandidates || characters+size > e.Options.MaxPayloadRunes {
			r.Truncated = true
			r.OmittedCandidates++
			return
		}
		r.Mentions[at].Candidates = append(r.Mentions[at].Candidates, c)
		positions[at] = append(positions[at], depth)
		entries++
		characters += size
	}
	// Reserve the minimum payload for each mention before spending the shared
	// budget on prose descriptions. Names and provenance must not lose to lore.
	for at, m := range original {
		if len(m.Candidates) == 0 {
			continue
		}
		reserve(at, 0)
	}
	maxDepth := 0
	for _, m := range original {
		maxDepth = max(maxDepth, len(m.Candidates))
	}
	// Reserve all authored alternatives before spending on descriptions or
	// optional public alternatives; IDs from different glossaries never collide.
	for depth := 1; depth < maxDepth; depth++ {
		for at, m := range original {
			if depth < len(m.Candidates) && m.Candidates[depth].Entry.Table == "glossary" {
				reserve(at, depth)
			}
		}
	}
	pending := entries
	for at := range original {
		for candidateAt, depth := range positions[at] {
			allowance := (e.Options.MaxPayloadRunes - characters) / pending
			base := r.Mentions[at].Candidates[candidateAt]
			baseRaw, _ := json.Marshal(base)
			baseSize := len([]rune(string(baseRaw)))
			contextRunes := []rune(original[at].Candidates[depth].Entry.Term.Context)
			low, high := 0, len(contextRunes)
			for low < high {
				mid := (low + high + 1) / 2
				c := base
				c.Entry.Term.Context = string(contextRunes[:mid])
				raw, _ := json.Marshal(c)
				if len([]rune(string(raw)))-baseSize <= allowance {
					low = mid
				} else {
					high = mid - 1
				}
			}
			base.Entry.Term.Context = string(contextRunes[:low])
			raw, _ := json.Marshal(base)
			characters += len([]rune(string(raw))) - baseSize
			r.Mentions[at].Candidates[candidateAt] = base
			if low < len(contextRunes) {
				r.ShortenedContexts++
			}
			pending--
		}
	}
	for depth := 1; depth < maxDepth; depth++ {
		for at, m := range original {
			if depth >= len(m.Candidates) || m.Candidates[depth].Entry.Table == "glossary" {
				continue
			}
			c := m.Candidates[depth]
			raw, _ := json.Marshal(c)
			size := len([]rune(string(raw)))
			if entries >= e.Options.MaxCandidates || characters+size > e.Options.MaxPayloadRunes {
				r.Truncated = true
				r.OmittedCandidates++
				continue
			}
			r.Mentions[at].Candidates = append(r.Mentions[at].Candidates, c)
			entries++
			characters += size
		}
	}
	selected := []Mention{}
	for _, m := range r.Mentions {
		if len(m.Candidates) == 0 {
			r.OmittedMentions++
			r.Truncated = true
		} else {
			selected = append(selected, m)
		}
	}
	r.Mentions = selected
	if r.Truncated {
		r.Warnings = append(r.Warnings, "dictionary_context_truncated")
	}
	return r
}
