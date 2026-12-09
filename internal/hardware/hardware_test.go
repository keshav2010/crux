package hardware

import "testing"

func TestSuggest(t *testing.T) {
	gb := func(n uint64) Info { return Info{RAMBytes: n << 30} }
	tests := []struct {
		ram  Info
		want []string
	}{
		{Info{}, []string{"llama3.2:3b"}},
		{gb(4), []string{"llama3.2:1b"}},
		{gb(8), []string{"llama3.2:1b", "llama3.2:3b"}},
		{gb(16), []string{"llama3.2:3b", "llama3.1:8b"}},
		{gb(64), []string{"qwen2.5:14b", "qwen2.5:32b"}},
	}
	for _, tt := range tests {
		var got []string
		for _, s := range Suggest(tt.ram) {
			got = append(got, s.Model)
		}
		if len(got) != len(tt.want) {
			t.Errorf("RAM %.0fGB: got %v, want %v", tt.ram.RAMGB(), got, tt.want)
			continue
		}
		for i := range got {
			if got[i] != tt.want[i] {
				t.Errorf("RAM %.0fGB: got %v, want %v", tt.ram.RAMGB(), got, tt.want)
			}
		}
	}
}

func TestDetectDoesNotPanic(t *testing.T) { _ = Detect() }

func TestCatalogFit(t *testing.T) {
	byName := func(i Info) map[string]CatalogEntry {
		m := map[string]CatalogEntry{}
		for _, e := range Catalog(i) {
			m[e.Model] = e
		}
		return m
	}
	small := byName(Info{RAMBytes: 8 << 30})
	for model, want := range map[string]string{
		"llama3.2:3b": FitGood,   // 2 GB on 8 GB RAM
		"llama3.1:8b": FitTight,  // 4.9 GB needs 6.9 GB, but not 11.8
		"qwen2.5:32b": FitTooBig, // 20 GB
		"all-minilm":  FitGood,
	} {
		if got := small[model].Fit; got != want {
			t.Errorf("%s on 8 GB: fit %q, want %q", model, got, want)
		}
	}
	if got := byName(Info{})["llama3.2:3b"].Fit; got != FitUnknown {
		t.Errorf("unknown RAM: fit %q, want unknown", got)
	}
	cat := Catalog(Info{RAMBytes: 16 << 30})
	for i := 1; i < len(cat); i++ {
		if cat[i-1].Kind == KindEmbedding && cat[i].Kind == KindChat {
			t.Fatal("chat models must come before embedding models")
		}
	}
}
