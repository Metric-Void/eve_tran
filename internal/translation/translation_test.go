package translation

import "testing"

func TestDecodePreservesOriginal(t *testing.T) {
	original := "  Bonjour !\n"
	result, err := Decode(`{"text":"Bonjour!","action":"unchanged_target_language","detected_languages":["fr"]}`,
		Request{Text: original, TargetLanguage: "fr"})
	if err != nil || result.Text != original {
		t.Fatalf("original was changed: %#v, %v", result, err)
	}
}

func TestDecodeRejectsInvalidResults(t *testing.T) {
	for _, raw := range []string{
		`{"text":"x","action":"invented","detected_languages":["en"]}`,
		`{"text":"","action":"translated","detected_languages":["en"]}`,
		`{"text":"x","action":"translated"}`,
		`{"action":"unchanged_target_language","detected_languages":["fr"]}`,
		`{"text":null,"action":"translated","detected_languages":[]}`,
		`{"text":"x","action":"translated","detected_languages":["en"],"extra":1}`,
		`{"text":"x","action":"translated","detected_languages":["nonsense_lang"]}`,
		`{"text":"x","action":"unchanged_multilingual","detected_languages":["en"]}`,
		`{"text":"x","action":"unchanged_target_language","detected_languages":["en"]}`,
		`{"text":"x","action":"unchanged_no_linguistic_content","detected_languages":[]}`,
		`{"text":"x","action":"translated","detected_languages":["en","EN"]}`,
		`{"text":"x","action":"translated","detected_languages":[]} {}`,
	} {
		if _, err := Decode(raw, Request{Text: "Bonjour", TargetLanguage: "fr"}); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestLanguages(t *testing.T) {
	for input, expected := range map[string]string{
		"cn": "zh", "ZH-cn": "zh-CN", "fr": "fr", "pt-br": "pt-BR",
	} {
		got, err := Language(input)
		if err != nil || got != expected {
			t.Errorf("%q: got %q, %v", input, got, err)
		}
	}
	for _, input := range []string{"", "und", "zh_CN", "not_a_real_language", " en"} {
		if _, err := Language(input); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
}
