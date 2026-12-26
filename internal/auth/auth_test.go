package auth

import "testing"

func TestOnlySubscription(t *testing.T) {
	if _, err := New("api_key"); err == nil {
		t.Fatal("accepted an API key")
	}
	p, err := New("subscription")
	if err != nil {
		t.Fatal(err)
	}
	if program, text := p.LoginProgram(); program[0] != "claude" || text == "" {
		t.Fatal(program, text)
	}
	if p.CheckAPIKeySource("none") != nil || p.CheckAPIKeySource("ANTHROPIC_API_KEY") == nil || p.CheckAPIKeySource("") == nil {
		t.Fatal("wrong source of the login")
	}
}

func TestSettings(t *testing.T) {
	for data, ok := range map[string]bool{
		"": true, " \n": true, `{"model":"opus"}`: true, `{"env":{"NODE_ENV":"test"}}`: true,
		`{"apiKeyHelper":"x"}`: false, `{"env":{"ANTHROPIC_API_KEY":"x"}}`: false, `{"env":{"ANTHROPIC_BASE_URL":""}}`: false,
		`{"env":{"CLAUDE_CODE_USE_BEDROCK":"1"}}`: false, `{"env":{"ANTHROPIC_API_KEY":"x"},"env":{}}`: false,
		`{"env":{"\u0041NTHROPIC_API_KEY":"x"}}`: false, `{`: false, `[]`: false, `{} {}`: false, "{\"a\":1} // x": false,
	} {
		if err := (subscription{}).CheckSettings("settings.json", []byte(data)); (err == nil) != ok {
			t.Errorf("%s: %v", data, err)
		}
	}
}
