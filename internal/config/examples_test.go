package config

import "testing"

func TestShippedExamples(t *testing.T) {
	for _, path := range []string{"../../configs/relay.example.yaml", "../../configs/relay.synthetic.yaml"} {
		t.Run(path, func(t *testing.T) {
			c, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if !c.Authentication.Enabled || len(c.Backends) != 1 {
				t.Fatal("unsafe/unexpected example")
			}
			if path == "../../configs/relay.example.yaml" &&
				c.Server.ResponseHeaderTimeout.Value() != c.Server.RequestTimeout.Value() {
				t.Fatal("real Ollama example should allow its full request timeout before response headers")
			}
			got := c.Backends[0].Models
			if len(got) != 2 || got[0] != "llama3.1:latest" || got[1] != "qwen2.5-coder:latest" {
				t.Fatalf("unexpected models: %v", got)
			}
		})
	}
}
