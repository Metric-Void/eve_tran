package translation

import "testing"

func TestProtectedContent(t *testing.T) {
	for _, test := range []struct {
		original, translated string
		valid                bool
	}{
		{"Move 12 Ravens to Jita.", "将12艘乌鸦级转移到吉他。", true},
		{"Move 12 Ravens.", "转移13艘乌鸦级。", false},
		{"Use https://example.com/a?id=12.", "使用 https://example.com/a?id=12。", true},
		{"Use https://example.com/a?id=12.", "使用 https://example.com/a?id=13。", false},
		{"Keep `type:638` and 50%.", "保留 `type:638` 和50%。", true},
		{"Keep `type:638`.", "保留 `type:639`。", false},
		{"<b>Move 2 ships</b>", "<b>转移2艘舰船</b>", true},
		{"<b>Move 2 ships</b>", "<i>转移2艘舰船</i>", false},
		{"<b><i>Move</i></b>", "<i><b>转移</b></i>", false},
		{"Move 2 ships and 2 drones.", "转移2艘舰船和无人机。", false},
		{"Keep 123e4567-e89b-12d3-a456-426614174000.", "保留123e4567-e89b-12d3-a456-426614174000。", true},
	} {
		if err := validateProtected(test.original, test.translated); (err == nil) != test.valid {
			t.Errorf("protected validation valid=%t want=%t: %v", err == nil, test.valid, err)
		}
	}
}
