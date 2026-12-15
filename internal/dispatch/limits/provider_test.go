package limits

import "testing"

// TestR10M8PriceOfProvider: a model of the second provider is priced by the
// installation's table, else as the dearest that table gives a model of
// no first-provider family, else as the dearest known; the first
// provider's prices are as before.
func TestR10M8PriceOfProvider(t *testing.T) {
	if PriceOfProvider("", "claude-haiku-5-5", nil) != Prices["claude-haiku-5-5"] {
		t.Error("the first provider's price changed")
	}
	if PriceOfProvider("codex", "gpt-x", nil) != Families["fable"] {
		t.Error("an unpriced model of the second provider is not the dearest known")
	}
	own := map[string]Price{"gpt-a": {1, 8, 0, 0, 0.1}, "gpt-b": {2, 16, 0, 0, 0.2}, "claude-opus-9": {50, 50, 0, 0, 1}}
	if PriceOfProvider("codex", "gpt-a", own) != own["gpt-a"] || PriceOfProvider("codex", "gpt-z", own) != own["gpt-b"] {
		t.Error("the installation's prices are not taken")
	}
	if d := DollarsOf("codex", "gpt-b", map[string]int64{"input_tokens": 1e6, "cache_read_input_tokens": 1e6, "output_tokens": 1e6}, own); d < 18.19 || d > 18.21 {
		t.Errorf("dollars %v, want 18.2", d)
	}
}
