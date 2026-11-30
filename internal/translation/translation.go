package translation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"eve-tran/internal/glossary"
	"eve-tran/internal/retrieval"

	"golang.org/x/text/language"
)

var ErrUnavailable = errors.New("translation provider is disabled")

const (
	Translated       = "translated"
	UnchangedTarget  = "unchanged_target_language"
	UnchangedMixed   = "unchanged_multilingual"
	UnchangedNonText = "unchanged_no_linguistic_content"
	SDEUnavailable   = "sde_grounding_unavailable"
)

type Request struct {
	Text           string
	TargetLanguage string
	Instructions   string
	Retriever      retrieval.Searcher
}

// MaxInstructionsRunes matches the public API's per-request guidance limit.
const MaxInstructionsRunes = 2000

func ValidateInstructions(value string) error {
	if !utf8.ValidString(value) || utf8.RuneCountInString(value) > MaxInstructionsRunes || strings.ContainsRune(value, 0) {
		return errors.New("instructions must be valid text of at most 2000 characters without NUL")
	}
	return nil
}

type Result struct {
	Text              string   `json:"text"`
	Action            string   `json:"action"`
	DetectedLanguages []string `json:"detected_languages"`
	RetrievalWarnings []string `json:"-"`
}

type Translator interface {
	Translate(context.Context, Request, []glossary.Term) (Result, error)
}

func Language(value string) (string, error) {
	if strings.EqualFold(value, "cn") {
		value = "zh"
	}
	if strings.TrimSpace(value) != value || strings.Contains(value, "_") {
		return "", errors.New("target_language must be a BCP-47 language tag")
	}
	tag, err := language.Parse(value)
	if err != nil || tag == language.Und {
		return "", errors.New("target_language must be a recognized BCP-47 language tag")
	}
	return tag.String(), nil
}

func HasLetters(text string) bool {
	for _, r := range text {
		if unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

// Decode validates structure independently of provider-side schema enforcement.
func Decode(raw string, request Request) (Result, error) {
	var result Result
	if len(raw) > 256<<10 {
		return result, errors.New("structured result exceeds size limit")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		return result, errors.New("structured result is not a JSON object")
	}
	for _, key := range []string{"text", "action", "detected_languages"} {
		value, present := fields[key]
		if !present || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return result, errors.New("structured result is missing a required value")
		}
	}
	decoder := json.NewDecoder(bytes.NewBufferString(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&result); err != nil {
		return result, fmt.Errorf("invalid structured result: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return result, errors.New("structured result contains trailing content")
	}
	if result.DetectedLanguages == nil || len(result.DetectedLanguages) > 8 {
		return result, errors.New("structured result requires a bounded language array")
	}
	seen := map[string]bool{}
	for i, lang := range result.DetectedLanguages {
		canonical, err := Language(lang)
		if err != nil || seen[canonical] {
			return result, errors.New("structured result has invalid or duplicate languages")
		}
		seen[canonical] = true
		result.DetectedLanguages[i] = canonical
	}
	switch result.Action {
	case Translated:
		if strings.TrimSpace(result.Text) == "" {
			return result, errors.New("translated text must not be empty")
		}
		if err := validateProtected(request.Text, result.Text); err != nil {
			return result, err
		}
	case UnchangedTarget:
		if len(result.DetectedLanguages) != 1 {
			return result, errors.New("target-language passthrough requires one prose language")
		}
		source, _ := language.Parse(result.DetectedLanguages[0])
		target, _ := language.Parse(request.TargetLanguage)
		sourceBase, _ := source.Base()
		targetBase, _ := target.Base()
		if sourceBase != targetBase {
			return result, errors.New("passthrough language does not match target")
		}
		result.Text = request.Text
	case UnchangedMixed:
		if len(result.DetectedLanguages) < 2 {
			return result, errors.New("multilingual passthrough requires multiple prose languages")
		}
		result.Text = request.Text
	case UnchangedNonText:
		if HasLetters(request.Text) || len(result.DetectedLanguages) != 0 {
			return result, errors.New("nonlinguistic passthrough contains linguistic content")
		}
		result.Text = request.Text
	default:
		return result, errors.New("invalid translation action")
	}
	return result, nil
}
