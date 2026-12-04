package ui

import "testing"

func TestSearchScoreMatchesNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, query string
		wantMatch   bool
	}{
		{"푸리나 수영복", "ㅍㄹㄴ", true},
		{"푸리나 수영복", "ㅍㄹㄴ ㅅ", true},
		{"푸리나", "풀", true},
		{"닭갈비", "닭ㄱ", true},
		{"ㅋㅋ 모드", "ㅋㄱ", true},
		{"Furina", "nahida", false},
	} {
		t.Run(tc.name+" / "+tc.query, func(t *testing.T) {
			t.Parallel()
			if score := searchScore(newSearchIndex(tc.name), tc.query); score < 0 || (score > 0) != tc.wantMatch {
				t.Errorf("searchScore(%q, %q) = %d, want match = %t", tc.name, tc.query, score, tc.wantMatch)
			}
		})
	}
}

func TestSearchScoreRanksExactBeforePrefixAndSubstring(t *testing.T) {
	t.Parallel()
	const query = "furina"
	exact := searchScore(newSearchIndex("Furina"), query)
	prefix := searchScore(newSearchIndex("Furina Swimsuit"), query)
	substring := searchScore(newSearchIndex("New Furina"), query)
	if exact <= prefix || prefix <= substring || substring <= 0 {
		t.Fatalf("expected exact > prefix > substring > 0, got %d, %d, %d", exact, prefix, substring)
	}
}

func TestSearchScoreRanksInitialBeforeJamoAndSimilarSound(t *testing.T) {
	t.Parallel()
	const query = "ㄱ"
	initial := searchScore(newSearchIndex("가"), query)
	jamo := searchScore(newSearchIndex("닭"), query)
	similar := searchScore(newSearchIndex("ㅋㅋ 모드"), query)
	if initial <= jamo || jamo <= similar || similar <= 0 {
		t.Fatalf("expected initial > jamo > similar sound > 0, got %d, %d, %d", initial, jamo, similar)
	}
}
