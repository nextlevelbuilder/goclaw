package providers

const (
	AIMLAPIDefaultAPIBase = "https://api.aimlapi.com/v1"
	AIMLAPIDefaultModel   = "openai/gpt-5-chat"
)

// NewAIMLAPIProvider creates the branded OpenAI-compatible provider and applies
// the attribution headers required on every inference request.
func NewAIMLAPIProvider(name, apiKey, apiBase string) *OpenAIProvider {
	if apiBase == "" {
		apiBase = AIMLAPIDefaultAPIBase
	}
	return NewOpenAIProvider(name, apiKey, apiBase, AIMLAPIDefaultModel).
		WithExtraHeaders(map[string]string{
			"X-AIMLAPI-Partner-ID":          "nextlevelbuilder",
			"X-AIMLAPI-Integration-Repo":    "nextlevelbuilder/goclaw",
			"X-AIMLAPI-Integration-Version": "1.0.0",
		})
}
