package providers

import "context"

// Ollama endpoints are served by the native /api/chat API, because the
// OpenAI-compat shim ignores options.num_ctx. Its request and response formats
// differ from OpenAI's (NDJSON instead of SSE, "message" instead of "choices"),
// so these calls go through OllamaProvider rather than the OpenAI codec.

func (p *OpenAIProvider) ollamaProvider() *OllamaProvider {
	p.ollamaOnce.Do(func() {
		native := NewOllamaProvider(p.name, p.apiBase, p.defaultModel, p.ollamaNumCtx, p.client).
			WithAPIKey(p.apiKey).
			WithThinkingEnabled(p.thinkingEnabled)
		native.retryConfig = p.retryConfig
		native.honorThinkingLevel = true
		p.ollamaNative = native
	})
	return p.ollamaNative
}

func (p *OpenAIProvider) chatOllamaNative(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	req.Model = p.resolveModel(req.Model)
	resp, err := p.ollamaProvider().Chat(ctx, req)
	if strip, _ := req.Options[OptStripThinking].(bool); strip && resp != nil {
		resp.Thinking = ""
	}
	return resp, err
}

func (p *OpenAIProvider) chatStreamOllamaNative(ctx context.Context, req ChatRequest, onChunk func(StreamChunk)) (*ChatResponse, error) {
	req.Model = p.resolveModel(req.Model)
	strip, _ := req.Options[OptStripThinking].(bool)
	resp, err := p.ollamaProvider().ChatStream(ctx, req, func(chunk StreamChunk) {
		if strip {
			chunk.Thinking = ""
		}
		if onChunk != nil && (chunk.Content != "" || chunk.Thinking != "") {
			onChunk(chunk)
		}
	})
	if err != nil {
		return nil, err
	}
	if strip && resp != nil {
		resp.Thinking = ""
	}
	if onChunk != nil {
		onChunk(StreamChunk{Done: true})
	}
	return resp, nil
}
