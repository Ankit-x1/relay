"""Standard-library client; no pip dependencies. Start Ollama and Relay first."""
import json
import os
import urllib.request

for model in ("llama3.1:latest", "qwen2.5-coder:latest"):
    payload = {"model": model, "messages": [{"role": "user", "content": "Explain a Go goroutine in two sentences."}], "stream": True, "max_tokens": 96}
    req = urllib.request.Request("http://127.0.0.1:8080/v1/chat/completions", data=json.dumps(payload).encode(), headers={"Authorization": "Bearer " + os.environ["RELAY_API_KEY"], "Content-Type": "application/json"})
    print(f"\n--- {model} ---", flush=True)
    done = False
    with urllib.request.urlopen(req, timeout=660) as response:
        for raw in response:
            line = raw.decode("utf-8").strip()
            if not line.startswith("data:"):
                continue
            data = line[5:].strip()
            if data == "[DONE]":
                done = True
                break
            event = json.loads(data)
            if "error" in event:
                raise RuntimeError(event["error"])
            for choice in event.get("choices", []):
                print(choice.get("delta", {}).get("content", ""), end="", flush=True)
    if not done:
        raise RuntimeError("Stream ended without [DONE]")
    print()
