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
	for tier, want := range map[string]int{"default": 1, "flex": 1, "priority": premiumFactor, "fast": premiumFactor, "PRIORITY": premiumFactor} {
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
	// "auto" lets the provider's account pick the tier, and the account's default can be a premium one that the
	// reservation, which holds a named tier at its factor, would not have counted.
	for _, tier := range []string{"auto", "AUTO", "scale", "", "priority "} {
		if _, err := CheckBody("chat", body(t, `{"model":"m","messages":[],"service_tier":"`+tier+`"}`)); err == nil {
			t.Errorf("the tier %q was accepted: only a tier that is named, and so priced, may be sent", tier)
		}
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
	route := Route{Kind: KindOpenAI, Price: Card{Input: 1, Output: 1}}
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

func TestAFileOrAudioPartMustHoldItsDataInTheRequestAndNotAnAddress(t *testing.T) {
	msg := func(part string) map[string]json.RawMessage {
		return body(t, `{"model":"m","messages":[{"role":"user","content":[`+part+`]}]}`)
	}
	for name, c := range map[string]struct {
		part string
		ok   bool
	}{
		"file data that is a data URL":       {`{"type":"file","file":{"file_data":"data:application/pdf;base64,JVBERi0=","filename":"a.pdf"}}`, true},
		"file data in capitals":              {`{"type":"file","file":{"file_data":"DATA:application/pdf;base64,JVBERi0="}}`, true},
		"file data that is an https address": {`{"type":"file","file":{"file_data":"https://e.com/x.pdf"}}`, false},
		"file data that is an http address":  {`{"type":"file","file":{"file_data":"http://e.com/x.pdf"}}`, false},
		"file data that is bare base64":      {`{"type":"file","file":{"file_data":"JVBERi0="}}`, false},
		"file data with a file id too":       {`{"type":"file","file":{"file_data":"data:application/pdf;base64,AA","file_id":"f"}}`, false},
		"audio that is base64":               {`{"type":"input_audio","input_audio":{"data":"UklGRiQAAABXQVZF","format":"wav"}}`, true},
		"audio that is url-safe base64":      {`{"type":"input_audio","input_audio":{"data":"UklGRi-_AAA=","format":"wav"}}`, true},
		"audio that is an https address":     {`{"type":"input_audio","input_audio":{"data":"https://e.com/a.wav","format":"wav"}}`, false},
		"audio with a scheme and no slashes": {`{"type":"input_audio","input_audio":{"data":"data:audio/wav;base64,AAAA","format":"wav"}}`, false},
		"audio with spaces":                  {`{"type":"input_audio","input_audio":{"data":"not base64 at all","format":"wav"}}`, false},
		"audio that is empty":                {`{"type":"input_audio","input_audio":{"data":"  ","format":"wav"}}`, false},
	} {
		_, err := CheckBody("chat", msg(c.part))
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v, want accepted=%v", name, err, c.ok)
		}
	}
}

func TestAPartAMessageAndAToolMayNotCarryAReferenceTheyDoNotDeclare(t *testing.T) {
	url := `{"url":"https://e.com/a.png"}`
	for name, js := range map[string]string{
		"a text part that also holds an image":   `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"hi","image_url":` + url + `}]}]}`,
		"an image part that also holds a file":   `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,AA"},"file":{"file_id":"f"}}]}]}`,
		"an image whose object names an address": `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,AA","file_url":"https://e.com/a"}}]}]}`,
		"a file whose object names a file id":    `{"model":"m","messages":[{"role":"user","content":[{"type":"file","file":{"file_data":"data:application/pdf;base64,AA","file_id":"f"}}]}]}`,
		"audio whose object names an address":    `{"model":"m","messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"AAAA","format":"wav","url":"https://e.com/a.wav"}}]}]}`,
		"a message that carries an image":        `{"model":"m","messages":[{"role":"user","content":"hi","image_url":` + url + `}]}`,
		"a message that carries a file id":       `{"model":"m","messages":[{"role":"user","content":"hi","file_id":"f"}]}`,
		"a message that carries audio":           `{"model":"m","messages":[{"role":"assistant","content":null,"audio":{"id":"a"}}]}`,
		"a reference key in other case":          `{"model":"m","messages":[{"role":"user","content":"hi","Image_URL":` + url + `}]}`,
		"a tool with a search setting beside it": `{"model":"m","messages":[],"tools":[{"type":"function","function":{"name":"f"},"web_search":{"enabled":true}}]}`,
		"a tool with a second function":          `{"model":"m","messages":[],"tools":[{"type":"function","function":{"name":"f"},"function_call":{"name":"g"}}]}`,
		"a part key in other case":               `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"hi","IMAGE_URL":` + url + `}]}]}`,
	} {
		if _, err := CheckBody("chat", body(t, js)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	for name, js := range map[string]string{
		"cache_control on a text part":     `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]}`,
		"cache_control on a tool":          `{"model":"m","messages":[],"tools":[{"type":"function","function":{"name":"f"},"cache_control":{"type":"ephemeral"}}]}`,
		"an assistant message with calls":  `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}"}}]}]}`,
		"a tool message":                   `{"model":"m","messages":[{"role":"tool","tool_call_id":"c","content":"result"}]}`,
		"a named message":                  `{"model":"m","messages":[{"role":"user","name":"ana","content":"hi"}]}`,
		"reasoning echoed on an assistant": `{"model":"m","messages":[{"role":"assistant","content":"x","reasoning_content":"thought","reasoning_details":[{"type":"reasoning.text"}]}]}`,
		"a detail on an image":             `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,AA","detail":"low"}}]}]}`,
	} {
		if _, err := CheckBody("chat", body(t, js)); err != nil {
			t.Errorf("%s was refused: %v", name, err)
		}
	}
}

func TestAKeyThatAppearsTwiceInOneObjectIsFoundWhereverItIs(t *testing.T) {
	for name, c := range map[string]struct {
		js  string
		key string
	}{
		"at the top":               {`{"n":3,"n":1}`, "n"},
		"in a nested object":       {`{"a":{"url":"https://e.com/a.png","url":"data:x"}}`, "url"},
		"deep in a message part":   {`{"messages":[{"content":[{"type":"image_url","image_url":{"url":"https://e","url":"data:x"}}]}]}`, "url"},
		"in other case":            {`{"image_url":{"url":"https://e","URL":"data:x"}}`, "URL"},
		"written with an escape":   {`{"model":"m","model":"n"}`, "model"},
		"a scalar repeated":        {`{"a":1,"a":2}`, "a"},
		"after a nested value":     {`{"a":{"b":1},"c":[1,2],"a":3}`, "a"},
		"inside a list of objects": {`{"x":[{"k":1},{"k":2,"k":3}]}`, "k"},
	} {
		got, dup := DuplicateKey([]byte(c.js))
		if !dup || got != c.key {
			t.Errorf("%s: DuplicateKey = %q %v, want %q", name, got, dup, c.key)
		}
	}
	for name, js := range map[string]string{
		"the same key in two objects":        `{"a":{"url":1},"b":{"url":2}}`,
		"the same key in two list items":     `{"messages":[{"role":"user"},{"role":"assistant"}]}`,
		"a key that is also a value":         `{"a":"a","b":"a"}`,
		"a nested key like its parent":       `{"a":{"a":{"a":1}}}`,
		"an empty object and empty list":     `{"a":{},"b":[]}`,
		"scalars after a nested object":      `{"a":{"x":1},"b":2,"c":3,"d":4}`,
		"scalars after a nested list":        `{"a":[1,2],"b":2,"c":3,"d":4}`,
		"a nested object between scalars":    `{"a":1,"b":{"c":2},"d":3,"e":{"f":4},"g":5}`,
		"keys that differ by more than case": `{"url":1,"urls":2,"u_r_l":3}`,
		"scalars in a list":                  `[1,1,"a","a",null,null]`,
		"a realistic request":                `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"hi"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AA"}}]}],"max_tokens":10}`,
		"not JSON":                           `{"a":`,
		"nothing":                            ``,
	} {
		if got, dup := DuplicateKey([]byte(js)); dup {
			t.Errorf("%s: DuplicateKey reported %q", name, got)
		}
	}
}

func TestNoKeyOfAMessageThatIsNotTextMayHoldAnAddressWhateverItIsCalled(t *testing.T) {
	for name, key := range map[string]string{
		"a made-up key":                     `"media":"https://e.com/a.png"`,
		"a pdf":                             `"pdf_url":"https://e.com/a.pdf"`,
		"a list of images":                  `"image_urls":["data:x","https://e.com/a.png"]`,
		"a url as a name":                   `"content_url":"http://e.com/a"`,
		"an address in capitals":            `"media":"HTTPS://E.COM/A.PNG"`,
		"an address after spaces":           `"media":"   https://e.com/a.png"`,
		"an address in a nested object":     `"extra":{"deep":{"deeper":["x",{"u":"https://e.com/a"}]}}`,
		"annotations that carry an address": `"annotations":[{"type":"url_citation","url_citation":{"url":"https://e.com/a"}}]`,
	} {
		js := `{"model":"m","messages":[{"role":"user","content":"hi",` + key + `}]}`
		if _, err := CheckBody("chat", body(t, js)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	// An address inside a tool call the model made is held to the same rule, so one cannot be sent back through it.
	call := `{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","url":"https://e.com/a","function":{"name":"f","arguments":"{}"}}]}`
	if _, err := CheckBody("chat", body(t, `{"model":"m","messages":[`+call+`]}`)); err == nil {
		t.Error("a tool call that holds an address was accepted")
	}
}

// A prompt that begins with a URL is words, and so are a model's reasoning and a tool's answer.
func TestTextThatBeginsWithAnAddressIsNotRefusedWhereItIsOnlyWords(t *testing.T) {
	for name, js := range map[string]string{
		"content that is an address":            `{"model":"m","messages":[{"role":"user","content":"https://example.com/page is broken, why?"}]}`,
		"a text part that is an address":        `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"https://example.com/a"}]}]}`,
		"a tool's answer that is an address":    `{"model":"m","messages":[{"role":"tool","tool_call_id":"c","content":"https://example.com/result"}]}`,
		"reasoning that begins with one":        `{"model":"m","messages":[{"role":"assistant","content":"x","reasoning_content":"http://e.com says"}]}`,
		"reasoning details that begin with":     `{"model":"m","messages":[{"role":"assistant","content":"x","reasoning_details":[{"type":"reasoning.text","text":"https://e.com first"}]}]}`,
		"a refusal":                             `{"model":"m","messages":[{"role":"assistant","content":null,"refusal":"https://e.com/policy"}]}`,
		"a tool call whose arguments hold one":  `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"fetch","arguments":"{\"url\":\"https://e.com/a\"}"}}]}]}`,
		"a tool definition that cites a schema": `{"model":"m","messages":[],"tools":[{"type":"function","function":{"name":"f","parameters":{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object"}}}]}`,
		"a response schema with an id":          `{"model":"m","messages":[],"response_format":{"type":"json_schema","json_schema":{"name":"x","schema":{"$id":"https://example.com/s","type":"object"}}}}`,
	} {
		if _, err := CheckBody("chat", body(t, js)); err != nil {
			t.Errorf("%s was refused: %v", name, err)
		}
	}
}
