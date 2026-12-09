package gateway

import (
	"encoding/json"
	"strings"
	"testing"
)

func body(t *testing.T, js string) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(js), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestAChatBodyIsLetThroughOnlyWithFieldsOnTheList(t *testing.T) {
	for name, js := range map[string]string{
		"the plain fields":    `{"model":"m","messages":[{"role":"user","content":"hi"}],"temperature":0,"max_tokens":10,"stream":true,"stream_options":{"include_usage":true}}`,
		"structured output":   `{"model":"m","messages":[],"response_format":{"type":"json_schema","json_schema":{"name":"x","schema":{}}}}`,
		"tools":               `{"model":"m","messages":[],"tools":[{"type":"function","function":{"name":"f"}}],"tool_choice":"auto","parallel_tool_calls":false}`,
		"openrouter routing":  `{"model":"m","messages":[],"provider":{"require_parameters":true,"only":["a"],"allow_fallbacks":false,"max_price":{"prompt":1}},"usage":{"include":true}}`,
		"reasoning":           `{"model":"m","messages":[],"reasoning":{"enabled":false},"thinking":{"type":"disabled"},"reasoning_effort":"low"}`,
		"null nested objects": `{"model":"m","messages":[],"provider":null,"reasoning":null}`,
	} {
		if _, err := CheckBody("chat", body(t, js)); err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}
	for name, c := range map[string]struct{ js, mentions string }{
		"a second model":                   {`{"model":"m","messages":[],"models":["a","b"]}`, `"models"`},
		"plugins":                          {`{"model":"m","messages":[],"plugins":[{"id":"web"}]}`, `"plugins"`},
		"a tier above standard":            {`{"model":"m","messages":[],"service_tier":"scale"}`, "service_tier"},
		"routing":                          {`{"model":"m","messages":[],"route":"fallback"}`, `"route"`},
		"best_of":                          {`{"model":"m","messages":[],"best_of":9}`, `"best_of"`},
		"audio":                            {`{"model":"m","messages":[],"modalities":["audio"]}`, `"modalities"`},
		"a field in other case":            {`{"model":"m","messages":[],"N":4}`, `"N"`},
		"an unknown provider key":          {`{"model":"m","messages":[],"provider":{"sort":"price"}}`, `"sort"`},
		"an unknown thinking key":          {`{"model":"m","messages":[],"thinking":{"depth":9}}`, `"depth"`},
		"a provider that is not an object": {`{"model":"m","messages":[],"provider":"fast"}`, "object"},
	} {
		_, err := CheckBody("chat", body(t, c.js))
		if err == nil || !strings.Contains(err.Message, c.mentions) {
			t.Errorf("%s: err = %v, want a refusal that names %s", name, err, c.mentions)
		}
	}
}

func TestTheRefusalNamesTheFieldAndNeverItsValue(t *testing.T) {
	_, err := CheckBody("chat", body(t, `{"model":"m","messages":[],"cost_limit":"sk-live-SECRET-VALUE"}`))
	if err == nil || !strings.Contains(err.Message, `"cost_limit"`) || strings.Contains(err.Message, "SECRET") {
		t.Errorf("err = %v, want the field named and the value absent", err)
	}
	for _, field := range []string{"messages", "model", "provider"} {
		if !strings.Contains(err.Message, field) {
			t.Errorf("the list of fields that are sent on omits %s: %s", field, err.Message)
		}
	}
}

// A null n asks for nothing, as it does for every other limit, so it is let through.
func TestNMustBeAWholeNumberOfOneOrMore(t *testing.T) {
	for js, ok := range map[string]bool{`1`: true, `2`: true, `16`: true, `0`: false, `-1`: false, `2.0`: false, `2.5`: false, `"3"`: false, `"many"`: false, `true`: false, `null`: true, `[]`: false, `1e2`: false, `9223372036854775807`: true, `9223372036854775808`: false, `99999999999999999999999`: false} {
		_, err := CheckBody("chat", body(t, `{"model":"m","messages":[],"n":`+js+`}`))
		if (err == nil) != ok {
			t.Errorf("n=%s: err = %v, want accepted=%v", js, err, ok)
		}
	}
}

func TestOnlyAPremiumServiceTierRaisesTheReservationAndOnlyByTheFactor(t *testing.T) {
	for tier, want := range map[string]int{"auto": 1, "default": 1, "flex": 1, "priority": premiumFactor, "fast": premiumFactor, "PRIORITY": premiumFactor} {
		got, err := CheckBody("chat", body(t, `{"model":"m","messages":[],"service_tier":"`+tier+`"}`))
		if err != nil || got != want {
			t.Errorf("tier %s = %d (%v), want %d", tier, got, err, want)
		}
	}
	if got, _ := CheckBody("chat", body(t, `{"model":"m","messages":[]}`)); got != 1 {
		t.Errorf("no tier = %d, want 1", got)
	}
	if got, _ := CheckBody("chat", body(t, `{"model":"m","messages":[],"service_tier":null}`)); got != 1 {
		t.Errorf("a null tier = %d, want 1", got)
	}
	if _, err := CheckBody("chat", body(t, `{"model":"m","messages":[],"service_tier":7}`)); err == nil {
		t.Error("a tier that is a number was accepted")
	}
}

func TestOnlyFunctionToolsAreSentOn(t *testing.T) {
	for js, ok := range map[string]bool{
		`[{"type":"function","function":{"name":"f"}}]`: true,
		`[]`:                              true,
		`null`:                            true,
		`[{"type":"web_search_preview"}]`: false,
		`[{"type":"code_interpreter"}]`:   false,
		`[{"type":"file_search"}]`:        false,
		`[{"function":{"name":"f"}}]`:     false,
		`[{"type":"function"},{"type":"web_search"}]`: false,
		`"function"`: false,
	} {
		_, err := CheckBody("chat", body(t, `{"model":"m","messages":[],"tools":`+js+`}`))
		if (err == nil) != ok {
			t.Errorf("tools=%s: err = %v, want accepted=%v", js, err, ok)
		}
	}
}

func TestAnEmbeddingsBodyIsHeldToItsOwnList(t *testing.T) {
	if _, err := CheckBody("embeddings", body(t, `{"model":"m","input":["a","b"],"dimensions":256,"encoding_format":"float","user":"u"}`)); err != nil {
		t.Errorf("an embeddings request was refused: %v", err)
	}
	for _, js := range []string{`{"model":"m","input":"a","messages":[]}`, `{"model":"m","input":"a","models":["x"]}`, `{"model":"m","input":"a","temperature":0}`} {
		if _, err := CheckBody("embeddings", body(t, js)); err == nil {
			t.Errorf("%s was accepted as embeddings", js)
		}
	}
	// A chat field list does not allow an embeddings field the chat API lacks.
	if _, err := CheckBody("chat", body(t, `{"model":"m","messages":[],"input":"x"}`)); err == nil {
		t.Error("a chat request with an embeddings field was accepted")
	}
}

func TestEveryMessagePartMustHoldItsDataInsideTheRequest(t *testing.T) {
	msg := func(part string) map[string]json.RawMessage {
		return body(t, `{"model":"m","messages":[{"role":"user","content":[`+part+`]}]}`)
	}
	for name, c := range map[string]struct {
		part string
		ok   bool
	}{
		"text":                  {`{"type":"text","text":"hi"}`, true},
		"an inline image":       {`{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}`, true},
		"an inline image, caps": {`{"type":"image_url","image_url":{"url":"DATA:image/png;base64,AAAA"}}`, true},
		"an inline file":        {`{"type":"file","file":{"file_data":"data:application/pdf;base64,AA","filename":"a.pdf"}}`, true},
		"inline audio":          {`{"type":"input_audio","input_audio":{"data":"AAAA","format":"wav"}}`, true},
		"an image by https":     {`{"type":"image_url","image_url":{"url":"https://x/y.png"}}`, false},
		"an image by http":      {`{"type":"image_url","image_url":{"url":"http://x/y.png"}}`, false},
		"an image by a string":  {`{"type":"image_url","image_url":"https://x/y.png"}`, false},
		"an image with no url":  {`{"type":"image_url","image_url":{}}`, false},
		"a file by id":          {`{"type":"file","file":{"file_id":"f"}}`, false},
		"a file with both":      {`{"type":"file","file":{"file_id":"f","file_data":"AA"}}`, false},
		"empty file data":       {`{"type":"file","file":{"file_data":"  "}}`, false},
		"audio with no data":    {`{"type":"input_audio","input_audio":{"format":"wav"}}`, false},
		"a part with no type":   {`{"text":"hi"}`, false},
		"a new kind of part":    {`{"type":"video_url","video_url":{"url":"data:video/mp4;base64,AA"}}`, false},
	} {
		_, err := CheckBody("chat", msg(c.part))
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v, want accepted=%v", name, err, c.ok)
		}
	}
	// A message whose content is a plain string, and a tool message with none, are not parts.
	for _, js := range []string{`{"model":"m","messages":[{"role":"user","content":"hi"}]}`, `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[]}]}`, `{"model":"m","messages":[]}`} {
		if _, err := CheckBody("chat", body(t, js)); err != nil {
			t.Errorf("%s was refused: %v", js, err)
		}
	}
	if _, err := CheckBody("chat", body(t, `{"model":"m","messages":"hi"}`)); err == nil {
		t.Error("messages that is not a list was accepted")
	}
}

func TestEveryOutputLimitMustBeAWholeNumberOfOneOrMore(t *testing.T) {
	for _, limit := range []string{
		`"max_tokens":%s`, `"max_completion_tokens":%s`, `"reasoning":{"max_tokens":%s}`, `"thinking":{"type":"enabled","budget_tokens":%s}`,
	} {
		for value, ok := range map[string]bool{
			`1`: true, `4096`: true, `1000000`: true, `null`: true,
			`9223372036854775807`: true, `9223372036854775808`: false, `99999999999999999999999`: false, `0`: false, `-5`: false, `1e6`: false, `5E6`: false, `1000000.0`: false, `2.5`: false, `"1000000"`: false, `"lots"`: false, `true`: false, `[]`: false, `{}`: false,
		} {
			js := `{"model":"m","messages":[],` + strings.Replace(limit, "%s", value, 1) + `}`
			_, err := CheckBody("chat", body(t, js))
			if (err == nil) != ok {
				t.Errorf("%s: err = %v, want accepted=%v", js, err, ok)
			}
		}
	}
	// A reasoning object with no budget, or a thinking object that is not one, is not a limit.
	if _, err := CheckBody("chat", body(t, `{"model":"m","messages":[],"reasoning":{"enabled":false}}`)); err != nil {
		t.Errorf("reasoning with no budget was refused: %v", err)
	}
}

func TestMessageContentThatIsNotAStringOrAListOfObjectsIsRefusedAndNotSkipped(t *testing.T) {
	msg := func(content string) map[string]json.RawMessage {
		return body(t, `{"model":"m","messages":[{"role":"user","content":`+content+`}]}`)
	}
	for name, c := range map[string]struct {
		content string
		ok      bool
	}{
		"a string":                          {`"hello"`, true},
		"null":                              {`null`, true},
		"an empty list":                     {`[]`, true},
		"a list of parts":                   {`[{"type":"text","text":"hi"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AA"}}]`, true},
		"a string beside a URL image":       {`["hi",{"type":"image_url","image_url":{"url":"https://x/y.png"}}]`, false},
		"a number beside a file by id":      {`[1,{"type":"file","file":{"file_id":"f"}}]`, false},
		"a null beside a URL image":         {`[null,{"type":"image_url","image_url":{"url":"http://x/y.png"}}]`, false},
		"a list of strings":                 {`["a","b"]`, false},
		"a list holding a list":             {`[[{"type":"image_url","image_url":{"url":"https://x/y.png"}}]]`, false},
		"an object":                         {`{"type":"image_url","image_url":{"url":"https://x/y.png"}}`, false},
		"a number":                          {`7`, false},
		"a boolean":                         {`true`, false},
		"a part whose type is not a string": {`[{"type":5}]`, false},
		"a part with no type":               {`[{"text":"hi"}]`, false},
	} {
		_, err := CheckBody("chat", msg(c.content))
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v, want accepted=%v", name, err, c.ok)
		}
		// A part with no usable type is named as that, and is not reported as an unknown kind.
		if name == "a part with no type" || name == "a part whose type is not a string" {
			if err == nil || !strings.Contains(err.Message, "has no type") {
				t.Errorf("%s: err = %v, want it to say the part has no type", name, err)
			}
		}
	}
	if _, err := CheckBody("chat", body(t, `{"model":"m","messages":[{"role":"assistant","tool_calls":[]}]}`)); err != nil {
		t.Errorf("a message with no content was refused: %v", err)
	}
}

func TestTheRefusalOfAnUnknownPartRepeatsItsTypeShortenedAndNothingElse(t *testing.T) {
	long := strings.Repeat("v", 500)
	_, err := CheckBody("chat", body(t, `{"model":"m","messages":[{"role":"user","content":[{"type":"`+long+`","secret":"sk-live-SECRET-VALUE"}]}]}`))
	if err == nil {
		t.Fatal("an unknown part was accepted")
	}
	if strings.Contains(err.Message, "SECRET") {
		t.Errorf("the refusal repeats a value other than the type: %s", err.Message)
	}
	if len(err.Message) > 250 || strings.Contains(err.Message, long) {
		t.Errorf("the type was repeated whole (%d characters): %.120s", len(err.Message), err.Message)
	}
}

// The check and the reservation must read a count the same way. For every value, a count the check
// accepts is the number the reservation uses, and one it refuses is read by the reservation as unset.
func TestWhatTheCheckAcceptsIsExactlyWhatTheReservationReads(t *testing.T) {
	values := []string{`1`, `2`, `16`, `4096`, `1000000`, `9223372036854775807`, `9223372036854775808`, `99999999999999999999999`, `0`, `-1`, `-0`, `1.0`, `2.0`, `2.5`, `1e2`, `1E2`, `"3"`, `"many"`, `true`, `null`, `[]`, `{}`, `[3]`}
	route := Route{Price: Card{Input: 1, Output: 1}}
	for _, v := range values {
		raw := json.RawMessage(v)
		accepted := positiveInteger(raw)
		n, ok := wholeNumber(raw)
		if accepted != ok {
			t.Errorf("%s: the check says %v and the reader says %v", v, accepted, ok)
		}
		// n, as the reservation reads it.
		gotN := completions(map[string]json.RawMessage{"n": raw})
		wantN := 1
		if accepted && n > 1 {
			wantN = n
		}
		if gotN != wantN {
			t.Errorf("n=%s: the reservation reads %d answers, want %d", v, gotN, wantN)
		}
		// max_tokens and the budgets, as the reservation reads them.
		wantOut := DefaultOutputCeiling
		if accepted {
			wantOut = n
		}
		for name, fields := range map[string]map[string]json.RawMessage{
			"max_tokens":            {"max_tokens": raw},
			"max_completion_tokens": {"max_completion_tokens": raw},
		} {
			if got := outputCeiling(&call{route: route, body: fields}); got != wantOut {
				t.Errorf("%s=%s: the reservation reads a ceiling of %d, want %d", name, v, got, wantOut)
			}
		}
		for name, fields := range map[string]map[string]json.RawMessage{
			"reasoning.max_tokens":   {"reasoning": json.RawMessage(`{"max_tokens":` + v + `}`)},
			"thinking.budget_tokens": {"thinking": json.RawMessage(`{"budget_tokens":` + v + `}`)},
		} {
			got := outputCeiling(&call{route: route, body: fields})
			want := DefaultOutputCeiling
			if accepted && n > want {
				want = n
			}
			if got != want {
				t.Errorf("%s=%s: the reservation reads a ceiling of %d, want %d", name, v, got, want)
			}
		}
	}
}

func TestAPremiumTierNeverTakesTheReservationPastTheMaximum(t *testing.T) {
	c := &Component{}
	huge := &call{route: Route{Price: Card{Input: 1e9, Output: 1e9}}, kind: "chat", tier: premiumFactor,
		body: map[string]json.RawMessage{"n": json.RawMessage(`1000000000000`), "max_tokens": json.RawMessage(`1000000000`)}, raw: make([]byte, 1<<20)}
	if got := c.estimate(huge); got != MaxMoney {
		t.Errorf("a huge premium request reserved %d, want it held at MaxMoney (%d)", got, MaxMoney)
	}
	// A request just under the maximum, scaled by the tier, is held and not wrapped.
	if got := scaled(MaxMoney-1, 2); got != MaxMoney {
		t.Errorf("scaled(MaxMoney-1, 2) = %d, want MaxMoney", got)
	}
	if got := scaled(MaxMoney/2, 2); got != MaxMoney {
		t.Errorf("scaled(MaxMoney/2, 2) = %d, want exactly MaxMoney", got)
	}
	if got := scaled(5*usd, 2); got != 10*usd {
		t.Errorf("scaled(5, 2) = %d, want 10 dollars", got)
	}
	for _, factor := range []int{0, -3, 1} {
		if got := scaled(7*usd, factor); got != 7*usd {
			t.Errorf("scaled(7, %d) = %d, want it unchanged", factor, got)
		}
	}
	// The standard tier is not scaled at all.
	std := *huge
	std.tier = 1
	if a, b := c.estimate(&std), c.estimate(&call{route: std.route, kind: "chat", tier: 0, body: std.body, raw: std.raw}); a != b {
		t.Errorf("tier 1 and tier 0 differ: %d and %d", a, b)
	}
}
