package tools

import "testing"

func TestExtractDDGResults_RedirectURL(t *testing.T) {
	tests := []struct {
		name string
		href string
		want string
	}{
		{
			name: "target with several query params",
			href: "//duckduckgo.com/l/?uddg=https%3A%2F%2Fexample.com%2Fwatch%3Fv%3Dabc%26list%3Dxyz%26t%3D10&amp;rut=123",
			want: "https://example.com/watch?v=abc&list=xyz&t=10",
		},
		{
			name: "uddg is not the first redirect param",
			href: "//duckduckgo.com/l/?kh=-1&amp;uddg=https%3A%2F%2Fexample.com%2F%3Fa%3D1%26b%3D2",
			want: "https://example.com/?a=1&b=2",
		},
		{
			name: "raw ampersand between redirect params",
			href: "//duckduckgo.com/l/?uddg=https%3A%2F%2Fexample.com%2F%3Fa%3D1%26b%3D2&rut=123",
			want: "https://example.com/?a=1&b=2",
		},
		{
			name: "escapes inside the target are decoded once",
			href: "//duckduckgo.com/l/?uddg=https%3A%2F%2Fexample.com%2F%3Fq%3Da%2526b&amp;rut=123",
			want: "https://example.com/?q=a%26b",
		},
		{
			name: "target without query",
			href: "//duckduckgo.com/l/?uddg=https%3A%2F%2Fexample.com%2Fabout&amp;rut=123",
			want: "https://example.com/about",
		},
		{
			name: "malformed uddg keeps the redirect URL",
			href: "//duckduckgo.com/l/?uddg=%zz",
			want: "//duckduckgo.com/l/?uddg=%zz",
		},
		{
			name: "direct link",
			href: "https://example.com/page",
			want: "https://example.com/page",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page := `<a rel="nofollow" class="result__a" href="` + tt.href + `">Example</a>`
			results, err := extractDDGResults(page, 1)
			if err != nil {
				t.Fatalf("extractDDGResults: %v", err)
			}
			if len(results) != 1 {
				t.Fatalf("got %d results, want 1", len(results))
			}
			if results[0].URL != tt.want {
				t.Errorf("URL = %q, want %q", results[0].URL, tt.want)
			}
		})
	}
}
