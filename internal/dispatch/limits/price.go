// Package limits measures what a point of each account's windows costs,
// in list-price dollars, and paces the strongest model so that its weekly
// room is spent by the reset (ADR 0105). It reads the
// log's records and enforces nothing.
package limits

import (
	"fmt"
	"strconv"
	"strings"
)

// Price is a model's list price in dollars a million tokens.
type Price struct {
	Input   float64 `json:"input"`
	Output  float64 `json:"output"`
	Write5m float64 `json:"cache_write_5m"`
	Write1h float64 `json:"cache_write_1h"`
	Read    float64 `json:"cache_read"`
}

// Prices are list prices by model id; Families by family, for an id not
// listed.
var (
	Prices = map[string]Price{
		"claude-fable-5-2":          {8, 40, 10, 16, 0.20},
		"claude-opus-5-5":           {4, 20, 5, 8, 0.20},
		"claude-sonnet-5-5":         {2, 10, 2.5, 4, 0.10},
		"claude-haiku-5-5":          {0.10, 0.50, 0.125, 0.20, 0.01},
		"claude-haiku-4-5-20251001": {1, 5, 1.25, 2, 0.10},
	}
	Families = map[string]Price{
		"fable":  {8, 40, 10, 16, 0.20},
		"opus":   {4, 20, 5, 8, 0.20},
		"sonnet": {2, 10, 2.5, 4, 0.10},
		"haiku":  {0.10, 0.50, 0.125, 0.20, 0.01},
	}
	familyOrder = []string{"haiku", "sonnet", "opus", "fable"}
)

// Family is a model's family by its id: fable, opus, sonnet, haiku, or ""
// for none of them.
func Family(model string) string {
	for _, f := range familyOrder {
		if strings.Contains(model, f) {
			return f
		}
	}
	return ""
}

// PriceOf is a model's price: its own, its family's, or the strongest
// family's where neither is known, so that an unknown model is never
// counted as cheap.
func PriceOf(model string, own map[string]Price) Price {
	if p, ok := own[model]; ok {
		return p
	}
	if p, ok := Prices[model]; ok {
		return p
	}
	if p, ok := Families[Family(model)]; ok {
		return p
	}
	return Families["fable"]
}

// Dollars is what an answer's tokens cost at list price. The tokens are
// named as the API names them; a cache write not split by lifetime is
// counted at the five-minute price.
func Dollars(model string, tokens map[string]int64, own map[string]Price) float64 {
	p := PriceOf(model, own)
	w1h := tokens["cache_creation.ephemeral_1h_input_tokens"]
	w5m, split := tokens["cache_creation.ephemeral_5m_input_tokens"]
	if !split {
		w5m = max(tokens["cache_creation_input_tokens"]-w1h, 0)
	}
	sum := float64(tokens["input_tokens"])*p.Input + float64(tokens["output_tokens"])*p.Output +
		float64(w5m)*p.Write5m + float64(w1h)*p.Write1h + float64(tokens["cache_read_input_tokens"])*p.Read
	return sum / 1e6
}

// ParsePrices reads an installation's prices: "MODEL=IN/OUT/W5M/W1H/READ"
// separated by commas or spaces.
func ParsePrices(s string) (map[string]Price, error) {
	out := map[string]Price{}
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' }) {
		model, list, ok := strings.Cut(f, "=")
		parts := strings.Split(list, "/")
		if !ok || model == "" || len(parts) != 5 {
			return nil, fmt.Errorf("price %q: want MODEL=IN/OUT/W5M/W1H/READ", f)
		}
		var v [5]float64
		for i, p := range parts {
			x, err := strconv.ParseFloat(p, 64)
			if err != nil || x < 0 {
				return nil, fmt.Errorf("price %q: %q is not a price", f, p)
			}
			v[i] = x
		}
		out[model] = Price{v[0], v[1], v[2], v[3], v[4]}
	}
	return out, nil
}

// PriceOfProvider is a model's price where its provider is named (ADR
// 0148, decision 3): the first provider's (none) as PriceOf; another's,
// its own price in the installation's table (dispatcher.limits.prices),
// else the dearest that table gives a model of no family of the first
// provider, else the dearest price known: a model nobody priced is never
// counted as cheap. The table built in here prices none of the second
// provider's models: their list prices are the installation's to say.
func PriceOfProvider(provider, model string, own map[string]Price) Price {
	if provider == "" {
		return PriceOf(model, own)
	}
	if p, ok := own[model]; ok {
		return p
	}
	dearest, found := Price{}, false
	for m, p := range own {
		if _, first := Prices[m]; first || Family(m) != "" {
			continue
		}
		if !found || p.Input+p.Output > dearest.Input+dearest.Output {
			dearest, found = p, true
		}
	}
	if found {
		return dearest
	}
	return Families["fable"]
}

// DollarsOf is Dollars for a model of the provider named. The second
// provider's use is recorded in the first's names (input not cached,
// cached input as cache_read_input_tokens, output), with no cache write.
func DollarsOf(provider, model string, tokens map[string]int64, own map[string]Price) float64 {
	if provider == "" {
		return Dollars(model, tokens, own)
	}
	p := PriceOfProvider(provider, model, own)
	sum := float64(tokens["input_tokens"])*p.Input + float64(tokens["output_tokens"])*p.Output + float64(tokens["cache_read_input_tokens"])*p.Read
	return sum / 1e6
}
