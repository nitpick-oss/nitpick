// Package skillsmcp serves agent skills over MCP as the Skills extension
// (SEP-2640) defines them: every file of a skill is a skill:// resource, and
// skills/list and skills/get return each skill's frontmatter with the digest
// and size of its files, so a host can verify what it loads.
//
// The Go SDK's method table is closed, so skills/list and skills/get are
// answered before the SDK sees the request: Wrap does it on a transport and
// Handler on an HTTP endpoint. Reading the files is ordinary resources/read,
// which the SDK serves once Register has added them.
package skillsmcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"path"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gopkg.in/yaml.v3"
)

// Extension is the capability key a server declares to say it serves skills.
const Extension = "io.modelcontextprotocol/skills"

// Limits are the Skills extension's caps on one skill. A catalog over them is
// refused at build time, so a host never has to refuse it at run time.
const (
	maxFiles = 512
	maxBytes = 16 << 20
)

// cacheTTLMs is how long a host may keep a listing. The skills are compiled
// into the binary, so they change only when the server is replaced.
const cacheTTLMs = 60_000

// File is one file of a skill, as skills/list describes it.
type File struct {
	URI    string `json:"uri"`
	Digest string `json:"digest"`
	Size   int    `json:"size"`
}

// Skill is one entry of skills/list.
type Skill struct {
	URI         string         `json:"uri"`
	Frontmatter map[string]any `json:"frontmatter"`
	Resources   []File         `json:"resources"`
}

// Catalog is a fixed set of skills and the bytes of their files.
type Catalog struct {
	skills []Skill
	bytes  map[string][]byte
}

// New reads one skill per directory under root in fsys. Each directory holds a
// SKILL.md whose frontmatter names the skill the way the directory does, which
// the extension requires so that a skill's name can be read from its URI.
func New(fsys fs.FS, root string) (*Catalog, error) {
	dirs, err := fs.ReadDir(fsys, root)
	if err != nil {
		return nil, fmt.Errorf("read the skills directory: %w", err)
	}
	c := &Catalog{bytes: map[string][]byte{}}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		sk, err := c.add(fsys, path.Join(root, d.Name()), d.Name())
		if err != nil {
			return nil, fmt.Errorf("skill %s: %w", d.Name(), err)
		}
		c.skills = append(c.skills, sk)
	}
	if len(c.skills) == 0 {
		return nil, fmt.Errorf("no skill under %s", root)
	}
	sort.Slice(c.skills, func(i, j int) bool { return c.skills[i].URI < c.skills[j].URI })
	return c, nil
}

func (c *Catalog) add(fsys fs.FS, dir, name string) (Skill, error) {
	var sk Skill
	var files []File
	var total int
	err := fs.WalkDir(fsys, dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(p, dir+"/")
		sum := sha256.Sum256(b)
		uri := "skill://" + name + "/" + rel
		files = append(files, File{URI: uri, Digest: "sha256:" + hex.EncodeToString(sum[:]), Size: len(b)})
		c.bytes[uri] = b
		total += len(b)
		return nil
	})
	if err != nil {
		return sk, err
	}
	if len(files) > maxFiles || total > maxBytes {
		return sk, fmt.Errorf("%d files and %d bytes exceed the %d files and %d bytes a skill may have", len(files), total, maxFiles, maxBytes)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].URI < files[j].URI })
	uri := "skill://" + name + "/SKILL.md"
	md, ok := c.bytes[uri]
	if !ok {
		return sk, errors.New("no SKILL.md")
	}
	fm, err := frontmatter(md)
	if err != nil {
		return sk, err
	}
	if fm["name"] != name {
		return sk, fmt.Errorf("frontmatter name %q must equal the directory name", fm["name"])
	}
	if d, _ := fm["description"].(string); strings.TrimSpace(d) == "" {
		return sk, errors.New("frontmatter has no description")
	}
	return Skill{URI: uri, Frontmatter: fm, Resources: files}, nil
}

// frontmatter returns the YAML block at the head of a SKILL.md as the JSON
// object skills/list carries.
func frontmatter(md []byte) (map[string]any, error) {
	rest, ok := strings.CutPrefix(string(md), "---\n")
	if !ok {
		return nil, errors.New("SKILL.md does not open with frontmatter")
	}
	block, _, ok := strings.Cut(rest, "\n---")
	if !ok {
		return nil, errors.New("SKILL.md frontmatter is not closed")
	}
	var fm map[string]any
	if err := yaml.Unmarshal([]byte(block), &fm); err != nil {
		return nil, fmt.Errorf("parse frontmatter: %w", err)
	}
	return fm, nil
}

// Subset returns a catalog of the named skills only. A name that is not in the
// catalog is an error, so a renamed skill cannot silently leave a caller
// without it.
func (c *Catalog) Subset(names ...string) (*Catalog, error) {
	out := &Catalog{bytes: map[string][]byte{}}
	for _, n := range names {
		uri := "skill://" + n + "/SKILL.md"
		i := sort.Search(len(c.skills), func(i int) bool { return c.skills[i].URI >= uri })
		if i == len(c.skills) || c.skills[i].URI != uri {
			return nil, fmt.Errorf("no skill named %s", n)
		}
		out.skills = append(out.skills, c.skills[i])
		for _, f := range c.skills[i].Resources {
			out.bytes[f.URI] = c.bytes[f.URI]
		}
	}
	sort.Slice(out.skills, func(i, j int) bool { return out.skills[i].URI < out.skills[j].URI })
	return out, nil
}

// Skills lists the entries, in URI order.
func (c *Catalog) Skills() []Skill { return append([]Skill(nil), c.skills...) }

// Register adds every file as a resource and declares the extension. It also
// points the model at the skills, since a host that does not know the
// extension still reads resources.
func (c *Catalog) Register(s *mcp.Server) {
	for _, sk := range c.skills {
		for _, f := range sk.Resources {
			r := &mcp.Resource{URI: f.URI, Name: strings.TrimPrefix(f.URI, "skill://"), Size: int64(f.Size), MIMEType: mimeOf(f.URI)}
			if f.URI == sk.URI {
				r.Name, _ = sk.Frontmatter["name"].(string)
				r.Description, _ = sk.Frontmatter["description"].(string)
			}
			s.AddResource(r, c.read)
		}
	}
}

// Options returns server options that declare the extension, so the SDK
// advertises it next to the capabilities it infers.
func Options(o *mcp.ServerOptions) *mcp.ServerOptions {
	if o == nil {
		o = &mcp.ServerOptions{}
	}
	if o.Capabilities == nil {
		o.Capabilities = &mcp.ServerCapabilities{}
	}
	o.Capabilities.AddExtension(Extension, nil)
	return o
}

func (c *Catalog) read(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
	b, ok := c.bytes[req.Params.URI]
	if !ok {
		return nil, mcp.ResourceNotFoundError(req.Params.URI)
	}
	return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: mimeOf(req.Params.URI), Text: string(b)}}}, nil
}

func mimeOf(uri string) string {
	if strings.HasSuffix(uri, ".md") {
		return "text/markdown"
	}
	if t := mime.TypeByExtension(path.Ext(uri)); t != "" {
		return t
	}
	return "text/plain"
}

// Answer replies to a skills/list or skills/get request. handled is false for
// any other message, which belongs to the SDK.
func (c *Catalog) Answer(msg jsonrpc.Message) (reply *jsonrpc.Response, handled bool) {
	req, ok := msg.(*jsonrpc.Request)
	if !ok || !req.IsCall() {
		return nil, false
	}
	var result any
	switch req.Method {
	case "skills/list":
		result = map[string]any{"resultType": "complete", "skills": c.Skills(), "ttlMs": cacheTTLMs, "cacheScope": "public"}
	case "skills/get":
		var p struct {
			URI string `json:"uri"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil || p.URI == "" {
			return fail(req, jsonrpc.CodeInvalidParams, "skills/get needs params.uri, the URI of the skill's SKILL.md"), true
		}
		i := sort.Search(len(c.skills), func(i int) bool { return c.skills[i].URI >= p.URI })
		if i == len(c.skills) || c.skills[i].URI != p.URI {
			return fail(req, resourceNotFound, "no skill is served at "+p.URI), true
		}
		result = map[string]any{"resultType": "complete", "skill": c.skills[i]}
	default:
		return nil, false
	}
	b, err := json.Marshal(result)
	if err != nil {
		return fail(req, jsonrpc.CodeInternalError, "encode the result"), true
	}
	return &jsonrpc.Response{ID: req.ID, Result: b}, true
}

// resourceNotFound is the code MCP gives a read of a resource that is not there.
const resourceNotFound = -32002

func fail(req *jsonrpc.Request, code int64, msg string) *jsonrpc.Response {
	return &jsonrpc.Response{ID: req.ID, Error: &jsonrpc.Error{Code: code, Message: msg}}
}
