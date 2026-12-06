package presets

import (
	"math"
	"strconv"
	"strings"
	"testing"
)

func intPtr(v int) *int {
	return &v
}

func TestEffectiveOptimalContextTokens(t *testing.T) {
	t.Run("default when nil", func(t *testing.T) {
		p := Preset{Name: "p", Description: "d", Agent: "claude", Model: "sonnet"}
		if got := p.EffectiveOptimalContextTokens(); got != DefaultOptimalContextTokens {
			t.Fatalf("EffectiveOptimalContextTokens() = %d, want %d", got, DefaultOptimalContextTokens)
		}
		if got := p.EffectiveOptimalContextTokensLabel(); got != "25000 (default)" {
			t.Fatalf("EffectiveOptimalContextTokensLabel() = %q, want %q", got, "25000 (default)")
		}
	})

	t.Run("explicit positive", func(t *testing.T) {
		p := Preset{Name: "p", Description: "d", Agent: "claude", Model: "sonnet", OptimalContextTokens: intPtr(40000)}
		if got := p.EffectiveOptimalContextTokens(); got != 40000 {
			t.Fatalf("EffectiveOptimalContextTokens() = %d, want 40000", got)
		}
		if got := p.EffectiveOptimalContextTokensLabel(); got != "40000" {
			t.Fatalf("EffectiveOptimalContextTokensLabel() = %q, want %q", got, "40000")
		}
	})

	t.Run("explicit zero disables", func(t *testing.T) {
		p := Preset{Name: "p", Description: "d", Agent: "claude", Model: "sonnet", OptimalContextTokens: intPtr(0)}
		if got := p.EffectiveOptimalContextTokens(); got != 0 {
			t.Fatalf("EffectiveOptimalContextTokens() = %d, want 0", got)
		}
		if got := p.EffectiveOptimalContextTokensLabel(); got != "disabled (0)" {
			t.Fatalf("EffectiveOptimalContextTokensLabel() = %q, want %q", got, "disabled (0)")
		}
	})
}

func TestValidateOptimalContextTokens(t *testing.T) {
	base := Preset{Name: "valid", Description: "desc", Agent: "claude", Model: "sonnet"}

	if err := base.Validate(); err != nil {
		t.Fatalf("nil OptimalContextTokens should be valid: %v", err)
	}

	pZero := base
	pZero.OptimalContextTokens = intPtr(0)
	if err := pZero.Validate(); err != nil {
		t.Fatalf("0 OptimalContextTokens should be valid: %v", err)
	}

	pPos := base
	pPos.OptimalContextTokens = intPtr(32000)
	if err := pPos.Validate(); err != nil {
		t.Fatalf("positive OptimalContextTokens should be valid: %v", err)
	}

	pNeg := base
	pNeg.OptimalContextTokens = intPtr(-1)
	err := pNeg.Validate()
	if err == nil || !strings.Contains(err.Error(), "optimal_context_tokens must be >= 0") {
		t.Fatalf("negative OptimalContextTokens error = %v, want optimal_context_tokens must be >= 0", err)
	}
}

func TestEncodeParseOptimalContextTokensRoundTrip(t *testing.T) {
	cases := []struct {
		name         string
		tokens       *int
		wantLine     string
		wantOmitted  bool
		wantEffValue int
	}{
		{
			name:         "nil omitted",
			tokens:       nil,
			wantOmitted:  true,
			wantEffValue: DefaultOptimalContextTokens,
		},
		{
			name:         "zero emitted",
			tokens:       intPtr(0),
			wantLine:     "optimal_context_tokens: 0",
			wantEffValue: 0,
		},
		{
			name:         "positive emitted",
			tokens:       intPtr(40000),
			wantLine:     "optimal_context_tokens: 40000",
			wantEffValue: 40000,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := Preset{
				Name:                 "review",
				Description:          "Code review preset",
				Agent:                "claude",
				Model:                "sonnet",
				OptimalContextTokens: tc.tokens,
			}
			encoded, err := Encode(in)
			if err != nil {
				t.Fatalf("Encode() error: %v", err)
			}
			text := string(encoded)
			if tc.wantOmitted {
				if strings.Contains(text, "optimal_context_tokens") {
					t.Fatalf("expected optimal_context_tokens omitted, got:\n%s", text)
				}
			} else if !strings.Contains(text, tc.wantLine+"\n") {
				t.Fatalf("expected %q in encoded preset, got:\n%s", tc.wantLine, text)
			}

			out, err := Parse(in.Name, encoded)
			if err != nil {
				t.Fatalf("Parse() error: %v", err)
			}
			if !in.Equal(out) {
				t.Fatalf("round-trip mismatch:\n got: %+v\nwant: %+v", out, in)
			}
			if got := out.EffectiveOptimalContextTokens(); got != tc.wantEffValue {
				t.Fatalf("EffectiveOptimalContextTokens() = %d, want %d", got, tc.wantEffValue)
			}
		})
	}
}

func TestParseOptimalContextTokensValidationErrors(t *testing.T) {
	cases := []struct {
		name    string
		yamlVal string
		wantErr string
	}{
		{name: "negative", yamlVal: "-10", wantErr: "must be >= 0"},
		{name: "string", yamlVal: `"25000"`, wantErr: "must be an integer"},
		{name: "bool true", yamlVal: "true", wantErr: "must be an integer"},
		{name: "bool false", yamlVal: "false", wantErr: "must be an integer"},
		{name: "float", yamlVal: "25.5", wantErr: "must be an integer"},
		{name: "null", yamlVal: "null", wantErr: "must be an integer"},
		{name: "list", yamlVal: "[25000]", wantErr: "must be an integer"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := "---\nagent: claude\nmodel: sonnet\noptimal_context_tokens: " + tc.yamlVal + "\n---\n\nDesc\n"
			_, err := Parse("test", []byte(raw))
			if err == nil {
				t.Fatalf("expected Parse error for %s, got nil", tc.yamlVal)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Parse error = %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}

	t.Run("unknown field lists optimal_context_tokens", func(t *testing.T) {
		raw := "---\nagent: claude\nmodel: sonnet\nbogus: 1\n---\n\nDesc\n"
		_, err := Parse("test", []byte(raw))
		if err == nil || !strings.Contains(err.Error(), "optimal_context_tokens") {
			t.Fatalf("unknown field error = %v, want allowed list containing optimal_context_tokens", err)
		}
	})
}

func TestPresetEqualOptimalContextTokens(t *testing.T) {
	base := Preset{Name: "p", Description: "d", Agent: "claude", Model: "sonnet"}

	a := base
	b := base
	if !a.Equal(b) {
		t.Fatal("nil vs nil should be equal")
	}

	b.OptimalContextTokens = intPtr(DefaultOptimalContextTokens)
	if a.Equal(b) {
		t.Fatal("nil vs explicit 25000 should not be equal")
	}

	a.OptimalContextTokens = intPtr(DefaultOptimalContextTokens)
	if !a.Equal(b) {
		t.Fatal("25000 vs 25000 should be equal")
	}

	b.OptimalContextTokens = intPtr(0)
	if a.Equal(b) {
		t.Fatal("25000 vs 0 should not be equal")
	}

	a.OptimalContextTokens = intPtr(0)
	if !a.Equal(b) {
		t.Fatal("0 vs 0 should be equal")
	}
}

func TestParseOptimalContextTokensInput(t *testing.T) {
	validCases := []struct {
		raw  string
		want *int
	}{
		{"", nil},
		{"   ", nil},
		{"default", nil},
		{"DEFAULT", nil},
		{"  Default  ", nil},
		{"0", intPtr(0)},
		{"off", intPtr(0)},
		{"OFF", intPtr(0)},
		{"disable", intPtr(0)},
		{"disabled", intPtr(0)},
		{"DISABLED", intPtr(0)},
		{"0k", intPtr(0)},
		{"0K", intPtr(0)},
		{"25k", intPtr(25000)},
		{"25K", intPtr(25000)},
		{"40k", intPtr(40000)},
		{" 128K ", intPtr(128000)},
		{"25000", intPtr(25000)},
		{"1", intPtr(1)},
	}

	for _, tc := range validCases {
		got, err := ParseOptimalContextTokensInput(tc.raw)
		if err != nil {
			t.Errorf("ParseOptimalContextTokensInput(%q) unexpected error: %v", tc.raw, err)
			continue
		}
		if !intPtrEqual(got, tc.want) {
			t.Errorf("ParseOptimalContextTokensInput(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}

	overflowK := strconv.FormatInt(math.MaxInt64, 10) + "k"
	invalidCases := []string{
		"-1",
		"-25000",
		"-25k",
		"-0",
		"+25000",
		"+25k",
		"25.5",
		"25.5k",
		"k",
		"K",
		"25 k",
		"25m",
		"abc",
		"true",
		overflowK,
	}

	for _, raw := range invalidCases {
		got, err := ParseOptimalContextTokensInput(raw)
		if err == nil {
			t.Errorf("ParseOptimalContextTokensInput(%q) = %v, want error", raw, got)
		}
	}
}
