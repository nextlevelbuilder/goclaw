package tools

import (
	"context"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/nextlevelbuilder/goclaw/internal/providers"
	"github.com/nextlevelbuilder/goclaw/internal/store"
)

func openAITyped(name, providerType string) providers.Provider {
	return providers.NewOpenAIProvider(name, "key", "https://example.com/v1", "m").WithProviderType(providerType)
}

func registryOf(ps ...providers.Provider) *providers.Registry {
	r := providers.NewRegistry(store.TenantIDFromContext)
	for _, p := range ps {
		r.Register(p)
	}
	return r
}

// chainPairs flattens a chain to "provider=model" for comparison.
func chainPairs(chain []MediaProviderEntry) []string {
	var out []string
	for _, e := range chain {
		out = append(out, e.Provider+"="+e.Model)
	}
	return out
}

func TestResolveMediaProviderChain_DefaultsMatchByType(t *testing.T) {
	priority := []string{"openrouter", "gemini", "anthropic", "claude-cli", "openai", "dashscope", "byteplus"}
	models := map[string]string{"openrouter": "or-m", "gemini": "gem-m", "openai": "oai-m", "dashscope": "ds-m", "byteplus": "bp-m"}

	tests := []struct {
		name  string
		provs []providers.Provider
		want  []string
	}{
		{
			name: "custom names, in priority order",
			provs: []providers.Provider{
				providers.NewDashScopeProvider("alibabacloud", "key", "", ""),
				providers.NewAnthropicProvider("key", providers.WithAnthropicName("claude")),
				openAITyped("aistudio-google", store.ProviderGeminiNative),
			},
			want: []string{"aistudio-google=gem-m", "claude=", "alibabacloud=ds-m"},
		},
		{
			name: "provider named after its type comes first",
			provs: []providers.Provider{
				openAITyped("backup", store.ProviderGeminiNative),
				openAITyped("gemini", store.ProviderGeminiNative),
				openAITyped("another", store.ProviderGeminiNative),
			},
			want: []string{"gemini=gem-m", "another=gem-m", "backup=gem-m"},
		},
		{
			name: "no type: exact name only",
			provs: []providers.Provider{
				openAITyped("gemini", ""),
				openAITyped("openai", store.ProviderOpenAICompat),
				&countingChatProvider{name: "claude-cli"},
				openAITyped("gemini-proxy", store.ProviderOpenAICompat),
				openAITyped("openai-local", store.ProviderOpenAICompat),
				providers.NewCodexProvider("openai-codex", nil, "", ""),
			},
			want: []string{"gemini=gem-m", "claude-cli=", "openai=oai-m"},
		},
		{
			name:  "type wins over a misleading name",
			provs: []providers.Provider{openAITyped("gemini", store.ProviderOpenRouter)},
			want:  []string{"gemini=or-m"},
		},
		{
			name: "coding plans are not defaults",
			provs: []providers.Provider{
				openAITyped("bailian", store.ProviderBailian),
				openAITyped("my-byteplus", store.ProviderBytePlusCoding),
			},
		},
		{name: "nothing registered"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chain := ResolveMediaProviderChain(context.Background(), "read_image", "", "", priority, models, registryOf(tt.provs...))
			if got := chainPairs(chain); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("chain = %v, want %v", got, tt.want)
			}
		})
	}
}

// Within a type, the provider named after it comes first, then the tenant's own
// ones, then those inherited from the master tenant. Other tenants' providers
// never appear.
func TestResolveMediaProviderChain_DefaultsPreferTenantProvider(t *testing.T) {
	tenantID := uuid.New()
	r := registryOf(openAITyped("a-master", store.ProviderGeminiNative), openAITyped("gemini", store.ProviderGeminiNative))
	r.RegisterForTenant(tenantID, openAITyped("z-tenant", store.ProviderGeminiNative))
	r.RegisterForTenant(uuid.New(), openAITyped("other-tenant", store.ProviderGeminiNative))

	chain := ResolveMediaProviderChain(store.WithTenantID(context.Background(), tenantID), "read_image", "", "",
		[]string{"gemini"}, map[string]string{"gemini": "gem-m"}, r)
	want := []string{"gemini=gem-m", "z-tenant=gem-m", "a-master=gem-m"}
	if got := chainPairs(chain); !reflect.DeepEqual(got, want) {
		t.Errorf("chain = %v, want %v", got, want)
	}
}

func TestResolveMediaProviderChain_SettingsSkipUnregistered(t *testing.T) {
	priority := []string{"gemini"}
	models := map[string]string{"gemini": "gem-m"}
	gemini := openAITyped("my-gemini", store.ProviderGeminiNative)

	tests := []struct {
		name     string
		settings string
		provs    []providers.Provider
		want     []string
	}{
		{
			name:     "keeps only registered entries",
			settings: `{"providers":[{"provider":"gone","model":"x","enabled":true},{"provider":"other","model":"y","enabled":true}]}`,
			provs:    []providers.Provider{gemini, openAITyped("other", "")},
			want:     []string{"other=y"},
		},
		{
			name:     "uses defaults when none is registered",
			settings: `{"providers":[{"provider":"gone","model":"x","enabled":true}]}`,
			provs:    []providers.Provider{gemini},
			want:     []string{"my-gemini=gem-m"},
		},
		{
			name:     "keeps the configured chain when there are no defaults either",
			settings: `{"providers":[{"provider":"gone","model":"x","enabled":true}]}`,
			want:     []string{"gone=x"},
		},
		{
			name:     "does not fall back to a provider switched off for the tool",
			settings: `{"providers":[{"provider":"gone","model":"x","enabled":true},{"provider":"my-gemini","enabled":false}]}`,
			provs:    []providers.Provider{gemini, openAITyped("second", store.ProviderGeminiNative)},
			want:     []string{"second=gem-m"},
		},
		{
			name:     "keeps the configured chain when every default is switched off",
			settings: `{"providers":[{"provider":"gone","model":"x","enabled":true},{"provider":"my-gemini","enabled":false}]}`,
			provs:    []providers.Provider{gemini},
			want:     []string{"gone=x"},
		},
		{
			name:     "an entry without a model keeps the provider's own default",
			settings: `{"providers":[{"provider":"bailian","enabled":true}]}`,
			provs:    []providers.Provider{openAITyped("bailian", store.ProviderBailian)},
			want:     []string{"bailian="},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := WithBuiltinToolSettings(context.Background(), BuiltinToolSettings{"read_image": []byte(tt.settings)})
			chain := ResolveMediaProviderChain(ctx, "read_image", "", "", priority, models, registryOf(tt.provs...))
			if got := chainPairs(chain); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("chain = %v, want %v", got, tt.want)
			}
		})
	}
}

// Anthropic cannot read an image by URL. A renamed Anthropic provider must
// refuse it too, instead of sending a request without the image.
func TestReadImage_RenamedAnthropicRefusesURL(t *testing.T) {
	p := providers.NewAnthropicProvider("key", providers.WithAnthropicName("claude"), providers.WithAnthropicBaseURL("http://127.0.0.1:1"))
	tool := NewReadImageTool(registryOf(p))
	_, _, err := tool.callProvider(context.Background(), nil, "claude", "", map[string]any{
		"_provider_type": ResolveProviderType(p),
		"images":         []providers.ImageContent{{URL: "https://93.184.216.34/a.png"}},
	})
	if err == nil || err.Error() != `provider "claude" does not support analyzing images directly from a URL` {
		t.Fatalf("err = %v, want the URL refusal", err)
	}
}
