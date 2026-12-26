package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// A request is held to a fixed list of fields. The gateway reserves room for one request by what the
// request says it will cost: its size, its output ceiling and the number of answers. A field that
// changes the bill in a way the reservation cannot see (a second model, a plugin, a dearer tier, an
// image fetched from a URL) would let a cap be passed by a multiple, so any field not on the list is
// refused and named. The list is what nitpick's own client sends, and a test in internal/llm drives the
// client through every option it has and fails if one is missing here.

// chatFields are the top-level fields of a chat request that are let through.
var chatFields = set("model", "messages", "stream", "stream_options", "temperature", "top_p", "top_k", "min_p",
	"max_tokens", "max_completion_tokens", "n", "stop", "seed", "frequency_penalty", "presence_penalty",
	"repetition_penalty", "logit_bias", "logprobs", "top_logprobs", "response_format", "tools", "tool_choice",
	"parallel_tool_calls", "user", "reasoning_effort", "reasoning", "thinking", "provider", "usage", "service_tier")

// embeddingFields are the top-level fields of an embeddings request that are let through.
var embeddingFields = set("model", "input", "dimensions", "encoding_format", "user")

// nested are the fields of the objects the client puts in a request, as far as the gateway looks.
var nested = map[string]map[string]bool{
	"provider":  set("only", "order", "ignore", "allow_fallbacks", "require_parameters", "data_collection", "max_price", "quantizations", "zdr"),
	"reasoning": set("enabled", "effort", "max_tokens", "exclude"),
	"thinking":  set("type", "budget_tokens"),
	"usage":     set("include"),
}

// serviceTiers are the tiers a request may name. Each has a price. Priority and fast bill above the standard
// rate. Auto is left out, since it hands the choice to the account behind the key.
var serviceTiers = set("default", "flex", "priority", "fast")

// premiumFactor is how many times the standard price a premium tier may bill. The reservation is held
// at that multiple, because the card prices the standard tier.
const premiumFactor = 2

func set(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

// ErrBody is a request the gateway will not send. Its message names the field and is safe to show. It
// repeats a field name and, for a message part of an unknown kind, that kind shortened to 80 characters. It
// repeats no other value: not a key, not a prompt.
type ErrBody struct{ Message string }

// Error implements error with the message that names the field.
func (e *ErrBody) Error() string { return e.Message }

func refuse(format string, a ...any) *ErrBody { return &ErrBody{Message: fmt.Sprintf(format, a...)} }

func names(m map[string]bool) string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

// CheckBody decides whether a request body may be sent. kind is "chat" or "embeddings". It returns
// the factor the reservation is multiplied by for the tier asked for, which is 1 for the standard
// tier. A request that is refused is described by the *ErrBody. It is exported so the client's own
// tests can hold what the client sends against it.
func CheckBody(kind string, fields map[string]json.RawMessage) (tierFactor int, _ *ErrBody) {
	allowed := chatFields
	if kind == "embeddings" {
		allowed = embeddingFields
	}
	for k := range fields {
		if !allowed[k] {
			return 1, refuse("the field %q is not one the gateway sends on, because it can change what a call costs in a way a spend cap cannot see. The fields it sends on are: %s", k, names(allowed))
		}
	}
	if kind == "embeddings" {
		return 1, checkEmbeddingInput(fields["input"])
	}
	// The reservation reads these as whole numbers. A value it cannot read (1e6, 1000000.0, "1000000")
	// would be ignored by it and honoured by a lenient provider, so each is refused unless it is one.
	for _, key := range []string{"n", "max_tokens", "max_completion_tokens"} {
		if raw, ok := fields[key]; ok && !isNull(raw) && !positiveInteger(raw) {
			return 1, refuse("%q must be a whole number of 1 or more", key)
		}
	}
	for _, f := range [][2]string{{"reasoning", "max_tokens"}, {"thinking", "budget_tokens"}} {
		if raw, ok := nestedRaw(fields[f[0]], f[1]); ok && !isNull(raw) && !positiveInteger(raw) {
			return 1, refuse("%q of %q must be a whole number of 1 or more", f[1], f[0])
		}
	}
	for obj, inner := range nested {
		raw, ok := fields[obj]
		if !ok || isNull(raw) {
			continue
		}
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) != nil {
			return 1, refuse("%q must be an object", obj)
		}
		for k := range m {
			if !inner[k] {
				return 1, refuse("the field %q of %q is not one the gateway sends on", k, obj)
			}
		}
	}
	factor := 1
	if raw, ok := fields["service_tier"]; ok && !isNull(raw) {
		var tier string
		if json.Unmarshal(raw, &tier) != nil || !serviceTiers[strings.ToLower(tier)] {
			return 1, refuse("service_tier must be one of: %s", names(serviceTiers))
		}
		if t := strings.ToLower(tier); t == "priority" || t == "fast" {
			factor = premiumFactor
		}
	}
	if err := checkTools(fields["tools"]); err != nil {
		return 1, err
	}
	if err := checkMessages(fields["messages"]); err != nil {
		return 1, err
	}
	return factor, nil
}

// checkEmbeddingInput lets through text and tokens: a string, a list of strings, a list of whole
// numbers, or a list of those lists. Some providers also take an object that names an image or a
// document to fetch, and bill for what they find in it.
func checkEmbeddingInput(raw json.RawMessage) *ErrBody {
	refused := refuse("input must be text, a list of texts, a list of tokens or a list of token lists: the gateway cannot count what anything else costs")
	if isText(raw) {
		return nil
	}
	list, ok := elements(raw)
	if !ok {
		return refused
	}
	if every(list, isText) || every(list, isToken) {
		return nil
	}
	if every(list, func(e json.RawMessage) bool {
		tokens, ok := elements(e)
		return ok && every(tokens, isToken)
	}) {
		return nil
	}
	return refused
}

func elements(raw json.RawMessage) ([]json.RawMessage, bool) {
	var list []json.RawMessage
	err := json.Unmarshal(raw, &list)
	return list, err == nil && list != nil
}

func every(list []json.RawMessage, is func(json.RawMessage) bool) bool {
	for _, e := range list {
		if !is(e) {
			return false
		}
	}
	return true
}

func isText(raw json.RawMessage) bool { return bytes.HasPrefix(bytes.TrimSpace(raw), []byte(`"`)) }

func isToken(raw json.RawMessage) bool {
	var n uint32
	return !isNull(raw) && json.Unmarshal(raw, &n) == nil
}

// nestedRaw is a field of an object as the JSON it was sent in, and false when it is not there.
func nestedRaw(raw json.RawMessage, key string) (json.RawMessage, bool) {
	var obj map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &obj) != nil {
		return nil, false
	}
	v, ok := obj[key]
	return v, ok
}

func isNull(raw json.RawMessage) bool { return string(bytes.TrimSpace(raw)) == "null" }

// wholeNumber reads a JSON number as a whole number of 1 or more that fits an int. It is the one rule
// for every count the gateway reads from a request: CheckBody refuses what it does not accept, and the
// reservation reads with it what CheckBody let through, so the two cannot come to disagree. Decoding
// into an int refuses what a provider might still read as a number and bill for: "2.0", "1e6", the
// string "3", and a run of digits too long for an int.
func wholeNumber(raw json.RawMessage) (int, bool) {
	var n int
	if json.Unmarshal(raw, &n) != nil || n < 1 {
		return 0, false
	}
	return n, true
}

func positiveInteger(raw json.RawMessage) bool {
	_, ok := wholeNumber(raw)
	return ok
}

// checkTools lets through function tools only. The provider's own tools, such as web search, code
// execution and file search, are billed per use and by a price the card does not hold.
func checkTools(raw json.RawMessage) *ErrBody {
	if len(raw) == 0 || isNull(raw) {
		return nil
	}
	var tools []map[string]json.RawMessage
	if json.Unmarshal(raw, &tools) != nil {
		return refuse("tools must be a list of function tools")
	}
	for _, t := range tools {
		var kind string
		if json.Unmarshal(t["type"], &kind) != nil || kind != "function" {
			return refuse("only function tools are sent on: a provider's own tools are billed by use at a price a spend cap cannot see")
		}
		// A function tool is a type and a function. A key beside them, such as a provider's search settings,
		// is read by a lenient provider as the tool it names.
		for k := range t {
			if !toolKeys[k] {
				return refuse("the field %s of a tool is not sent on", quote(k))
			}
		}
	}
	return nil
}

// messageTextKeys are the keys of a message that hold text or structure the model reads, where a string
// that begins with an address is only words: a prompt may begin with a URL. Every other key of a message is
// held to holdsAddress.
var messageTextKeys = set("role", "content", "name", "tool_call_id", "reasoning", "reasoning_content", "reasoning_details", "refusal")

// holdsAddress reports whether a JSON value is, or holds anywhere inside it, a string that begins with
// http:// or https://, ignoring case and space at the start.
func holdsAddress(raw json.RawMessage) bool {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return false
	}
	return addressIn(v)
}

func addressIn(v any) bool {
	switch x := v.(type) {
	case string:
		t := strings.ToLower(strings.TrimSpace(x))
		return strings.HasPrefix(t, "http://") || strings.HasPrefix(t, "https://")
	case []any:
		for _, e := range x {
			if addressIn(e) {
				return true
			}
		}
	case map[string]any:
		for _, e := range x {
			if addressIn(e) {
				return true
			}
		}
	}
	return false
}

// toolKeys are the keys of a function tool that are let through. cache_control marks a prompt for caching.
var toolKeys = set("type", "function", "cache_control")

// partKeys lists the keys each kind of message part may carry. objectKeys lists the keys of the object a
// part holds. Any other key is refused. A lenient provider reads a stray key as the thing it names, and a
// text part with an image_url beside it would send an image the request does not contain.
var partKeys = map[string]map[string]bool{
	"text":        set("type", "text", "cache_control"),
	"image_url":   set("type", "image_url", "cache_control"),
	"input_audio": set("type", "input_audio", "cache_control"),
	"file":        set("type", "file", "cache_control"),
}
var objectKeys = map[string]map[string]bool{
	"image_url":   set("url", "detail"),
	"input_audio": set("data", "format"),
	"file":        set("file_data", "filename"),
}

// referenceKeys are names a message may not carry. Each one holds, or points at, something the provider
// fetches or keeps, and the reservation cannot count it.
var referenceKeys = set("image_url", "image", "images", "file", "files", "file_id", "file_ids", "input_audio", "audio",
	"video", "video_url", "attachments", "documents", "url")

// checkMessages refuses a content part that names something outside the request. The reservation counts
// the request's bytes as its input, which holds for text and for data inside the request, and not for an
// image or a file the provider fetches itself: a hundred bytes of address can bill thousands of tokens.
func checkMessages(raw json.RawMessage) *ErrBody {
	if len(raw) == 0 || isNull(raw) {
		return nil
	}
	var messages []map[string]json.RawMessage
	if json.Unmarshal(raw, &messages) != nil {
		return refuse("messages must be a list of objects")
	}
	for _, m := range messages {
		for k, v := range m {
			if referenceKeys[strings.ToLower(k)] {
				return refuse("a message may not carry the field %s: what it names is not in the request", quote(k))
			}
			// The names above are the ones known to hold a reference, and a list of names is always one name
			// behind. So no key other than the ones that hold text may hold an address, whatever it is called.
			if !messageTextKeys[k] && holdsAddress(v) {
				return refuse("the field %s of a message holds an address, and the gateway cannot count what is fetched from one", quote(k))
			}
		}
		parts, err := contentParts(m["content"])
		if err != nil {
			return err
		}
		for _, p := range parts {
			var kind string
			if json.Unmarshal(p["type"], &kind) != nil {
				return refuse("a message part has no type")
			}
			if keys, known := partKeys[kind]; known {
				for k := range p {
					if !keys[k] {
						return refuse("the field %s of a %s part is not sent on", quote(k), quote(kind))
					}
				}
			}
			if keys, known := objectKeys[kind]; known {
				if err := checkObjectKeys(p[kind], keys, kind); err != nil {
					return err
				}
			}
			switch kind {
			case "text":
			case "image_url":
				if !inline(p["image_url"], "url") {
					return refuse("an image must be sent inside the request as a data: address: the gateway cannot count what the provider fetches from a URL")
				}
			case "input_audio":
				if !inline(p["input_audio"], "data") {
					return refuse("audio must be sent inside the request")
				}
			case "file":
				if !inline(p["file"], "file_data") {
					return refuse("a file must be sent inside the request: the gateway cannot count a file the provider holds")
				}
			default:
				return refuse("a message part of type %s is not sent on", quote(kind))
			}
		}
	}
	return nil
}

// contentParts reads a message's content as the parts it is made of. A string or null has none to check.
// A list must hold only objects. Anything else is refused and never skipped. A provider may read a list
// with a bare string beside a part, or content that is an object, part by part, and treating either as
// plain text would let an image fetched from a URL through unchecked.
func contentParts(raw json.RawMessage) ([]map[string]json.RawMessage, *ErrBody) {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || isNull(t) || t[0] == '"' {
		return nil, nil
	}
	if t[0] != '[' {
		return nil, refuse("message content must be a string or a list of parts")
	}
	var elements []json.RawMessage
	if json.Unmarshal(t, &elements) != nil {
		return nil, refuse("message content must be a string or a list of parts")
	}
	parts := make([]map[string]json.RawMessage, 0, len(elements))
	for _, e := range elements {
		var part map[string]json.RawMessage
		if json.Unmarshal(e, &part) != nil || part == nil {
			return nil, refuse("every part of a message's content must be an object")
		}
		parts = append(parts, part)
	}
	return parts, nil
}

// checkObjectKeys refuses a key of the object a part holds that is not one the part declares. A bare string
// (an image's address) has no keys and is judged by inline.
func checkObjectKeys(raw json.RawMessage, allowed map[string]bool, kind string) *ErrBody {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return nil
	}
	for k := range obj {
		if !allowed[k] {
			return refuse("the field %s of the %s in a message part is not sent on", quote(k), quote(kind))
		}
	}
	return nil
}

var base64Text = regexp.MustCompile(`^[A-Za-z0-9+/_-]+={0,2}$`)

// inline reports whether an object's field holds its data itself and not a reference to it. An image's
// address and a file's data must be data: URLs, and audio's data must be base64 text. Each of the three
// could otherwise be an address the provider fetches, or a file it holds, and it bills by what it finds.
func inline(raw json.RawMessage, field string) bool {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		// image_url may also be a bare string.
		var s string
		return field == "url" && json.Unmarshal(raw, &s) == nil && isDataURL(s)
	}
	var v string
	if json.Unmarshal(obj[field], &v) != nil || strings.TrimSpace(v) == "" {
		return false
	}
	switch field {
	case "url", "file_data":
		return isDataURL(v)
	case "data":
		return base64Text.MatchString(strings.TrimSpace(v))
	}
	return false
}

func isDataURL(s string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(s)), "data:")
}

// DuplicateKey names the first key that appears twice in one object anywhere in a JSON document, and
// reports whether there is one. Case is ignored, since a provider whose decoder folds case reads "URL" as
// "url". Go keeps the last of two equal keys and some decoders keep the first. The gateway forwards nested
// objects as they came, so a repeated key lets it and the provider read two different requests. A document
// that is not valid JSON reports none, and is refused where it is parsed.
func DuplicateKey(raw []byte) (string, bool) {
	type frame struct {
		keys      map[string]bool
		isObject  bool
		expectKey bool
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var stack []*frame
	valueDone := func() {
		if n := len(stack); n > 0 && stack[n-1].isObject {
			stack[n-1].expectKey = true
		}
	}
	for {
		tok, err := dec.Token()
		if err != nil {
			return "", false
		}
		if d, ok := tok.(json.Delim); ok {
			switch d {
			case '{':
				stack = append(stack, &frame{keys: map[string]bool{}, isObject: true, expectKey: true})
			case '[':
				stack = append(stack, &frame{})
			default:
				stack = stack[:len(stack)-1]
				valueDone()
			}
			continue
		}
		if n := len(stack); n > 0 && stack[n-1].isObject && stack[n-1].expectKey {
			key, _ := tok.(string)
			folded := strings.ToLower(key)
			if stack[n-1].keys[folded] {
				return key, true
			}
			stack[n-1].keys[folded] = true
			stack[n-1].expectKey = false
			continue
		}
		valueDone()
	}
}
