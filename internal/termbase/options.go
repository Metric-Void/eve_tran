// Package termbase matches dictionary names and aliases to source-text spans.
// It neither translates text nor treats contextual descriptions as lookup keys.
package termbase

import "errors"

type Options struct {
	Mode                 string  `yaml:"mode" json:"mode"`
	Fuzzy                bool    `yaml:"fuzzy" json:"fuzzy"`
	MinRunes             int     `yaml:"min_runes" json:"min_runes"`
	MaxSpanRunes         int     `yaml:"max_span_runes" json:"max_span_runes"`
	MinPrefixRatio       float64 `yaml:"min_prefix_ratio" json:"min_prefix_ratio"`
	MinEditSimilarity    float64 `yaml:"min_edit_similarity" json:"min_edit_similarity"`
	MinEditRunes         int     `yaml:"min_edit_runes" json:"min_edit_runes"`
	MaxEdits             int     `yaml:"max_edits" json:"max_edits"`
	MinSubsequenceRatio  float64 `yaml:"min_subsequence_ratio" json:"min_subsequence_ratio"`
	MinSubsequenceRunes  int     `yaml:"min_subsequence_runes" json:"min_subsequence_runes"`
	CandidatesPerMention int     `yaml:"candidates_per_mention" json:"candidates_per_mention"`
	MaxMentions          int     `yaml:"max_mentions" json:"max_mentions"`
	MaxCandidates        int     `yaml:"max_candidates" json:"max_candidates"`
	MaxContextRunes      int     `yaml:"max_context_runes" json:"max_context_runes"`
	MaxPayloadRunes      int     `yaml:"max_payload_runes" json:"max_payload_runes"`
	MaxFuzzyCandidates   int     `yaml:"max_fuzzy_candidates" json:"max_fuzzy_candidates"`
	MaxFuzzyComparisons  int     `yaml:"max_fuzzy_comparisons" json:"max_fuzzy_comparisons"`
	ExpandGlossary       bool    `yaml:"expand_glossary" json:"expand_glossary"`
	RerankAmbiguous      bool    `yaml:"rerank_ambiguous" json:"rerank_ambiguous"`
	MaxRerankGroups      int     `yaml:"max_rerank_groups" json:"max_rerank_groups"`
	RerankWindowRunes    int     `yaml:"rerank_window_runes" json:"rerank_window_runes"`
}

func Defaults() Options {
	return Options{Mode: "dictionary", Fuzzy: true, MinRunes: 2, MaxSpanRunes: 48,
		MinPrefixRatio: 0.5, MinEditSimilarity: 0.8, MinEditRunes: 4, MaxEdits: 2,
		MinSubsequenceRatio: 0.65, MinSubsequenceRunes: 3,
		CandidatesPerMention: 3, MaxMentions: 256, MaxCandidates: 256,
		MaxContextRunes: 240, MaxPayloadRunes: 48000, MaxFuzzyCandidates: 128,
		MaxFuzzyComparisons: 100000, ExpandGlossary: true, MaxRerankGroups: 4, RerankWindowRunes: 128}
}

func (o Options) Validate() error {
	if o.Mode != "dictionary" && o.Mode != "hybrid" {
		return errors.New("retrieval.mode must be dictionary or hybrid")
	}
	if o.MinRunes < 1 || o.MinRunes > 8 || o.MaxSpanRunes < o.MinRunes || o.MaxSpanRunes > 256 ||
		!(o.MinPrefixRatio > 0 && o.MinPrefixRatio <= 1) || !(o.MinEditSimilarity > 0 && o.MinEditSimilarity <= 1) ||
		o.MinEditRunes < 2 || o.MinEditRunes > 64 || o.MaxEdits < 0 || o.MaxEdits > 4 ||
		!(o.MinSubsequenceRatio > 0 && o.MinSubsequenceRatio <= 1) || o.MinSubsequenceRunes < 2 || o.MinSubsequenceRunes > 64 ||
		o.CandidatesPerMention < 1 || o.CandidatesPerMention > 20 || o.MaxMentions < 1 || o.MaxMentions > 2048 ||
		o.MaxCandidates < 1 || o.MaxCandidates > 2048 || o.MaxContextRunes < 0 || o.MaxContextRunes > 4000 ||
		o.MaxPayloadRunes < 1024 || o.MaxPayloadRunes > 256000 || o.MaxFuzzyCandidates < 1 || o.MaxFuzzyCandidates > 4096 ||
		o.MaxFuzzyComparisons < 1 || o.MaxFuzzyComparisons > 2000000 || o.MaxRerankGroups < 0 || o.MaxRerankGroups > 32 ||
		o.RerankWindowRunes < 0 || o.RerankWindowRunes > 2048 {
		return errors.New("invalid dictionary retrieval thresholds or work/context budgets")
	}
	return nil
}
