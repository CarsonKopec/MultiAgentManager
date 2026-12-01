package adapter

import "testing"

func TestClassify(t *testing.T) {
	cases := map[string]string{
		"Your current account is not eligible for Gemini Code Assist for individuals. To use it you must be 18 years old or older.": "auth",
		"Error 400, Message: API key not valid. Please pass a valid API key.":                                                       "auth",
		"Invalid API key · Please run /login":                                                                                       "auth",
		"429 Too Many Requests: rate limit exceeded":                                                                                "quota",
		"prompt is too long: 250000 tokens > 200000 maximum":                                                                        "context_exhausted",
		"model 'qwen3' not found, try pulling it first":                                                                             "model_unavailable",
		"dial tcp 127.0.0.1:11434: connect: connection refused":                                                                     "network",
		"something unexpected happened":                                                                                             "error",
	}
	for in, want := range cases {
		if got := Classify(in); got != want {
			t.Errorf("Classify(%q) = %s, want %s", in, got, want)
		}
	}
}
