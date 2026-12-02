package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// Structured extras can be submitted through the two non-JSON channels as well:
// the URL query string and urlencoded/multipart form bodies. The parameter
// names encode the nested extras document with the following deterministic
// grammar. All parameter values are percent-decoded once (standard
// application/x-www-form-urlencoded decoding) and become JSON strings; the
// structure (objects and arrays) is derived solely from the key path.
//
// Three equivalent key shapes are accepted:
//
//  1. Explicit bracket paths under the "extras" root, matching the JSON field
//     name:
//
//	extras[client::notification][click][url]=https%3A%2F%2Fexample.com%2F
//	extras[client::display][contentType]=text%2Fmarkdown
//	extras[home::lights][colors][]=red
//	extras[home::lights][colors][]=blue
//	extras[home::lights][switches][0]=on
//
//  2. Explicit dot paths under the "extras" root:
//
//	extras.client::notification.click.url=https%3A%2F%2Fexample.com%2F
//
//  3. Direct namespace paths (the convention proposed in gotify/server#185),
//     where the first path segment is the extras namespace key (it must
//     contain "::"):
//
//	client::display.contentType=text/markdown
//	client::notification.click.url=https%3A%2F%2Fexample.com%2Fp%3Fa%3D1%26b%3D2
//
// Path segments are separated by "." or enclosed in square brackets; both
// separators may be mixed. A segment consisting only of digits is an array
// index (indices must be contiguous from zero). An empty bracket segment
// ("[]") appends the value to an array in parameter order. Inside bracket and
// bare segments the escape sequences "\\", "\[" , "\]" and "\." encode the
// literal characters, so keys may contain the separator characters.
//
// Every leaf path may be assigned at most once (repeated "[]" append parameters
// are the sanctioned array repetition). Assigning a scalar to a path that is
// also used as a container (or vice versa), mixing map and array segments at the
// same node, repeating a leaf, or combining the bare "extras" JSON parameter
// with path parameters is rejected with HTTP 400 before the message is stored
// or streamed. Error descriptions only contain the logical extras path and a
// generic reason; they never include the raw request URI, query string, token
// or parameter values.

const (
	extrasRootName = "extras"

	maxExtrasKeyLength  = 4096
	maxExtrasPathDepth  = 64
	maxExtrasParamCount = 10000
)

// extrasPair is one decoded query/form parameter in wire order.
type extrasPair struct {
	Key   string
	Value string
}

// extrasStep is one parsed key path segment.
type extrasStep struct {
	// name is the literal map key for ordinary segments.
	name string
	// index is the array index when numeric is true.
	index int
	// numeric marks a digit-only segment interpreted as an array index.
	numeric bool
	// append marks an empty "[]" segment that appends one array element.
	append bool
}

// requestFormChannels returns the two non-JSON submission channels without
// overlap: the URL query values and the form-body values. The body channel is
// selected by content type exactly as Gin's form binding does:
// application/x-www-form-urlencoded uses PostForm (body only),
// multipart/form-data uses MultipartForm.Value (the stdlib also copies those
// into PostForm, so it must not be read a second time), and any other/empty
// content type has no parsed form body.
func requestFormChannels(ctx *gin.Context) (query, body url.Values) {
	query = ctx.Request.URL.Query()
	switch ctx.ContentType() {
	case binding.MIMEMultipartPOSTForm:
		if ctx.Request.MultipartForm != nil {
			body = url.Values(ctx.Request.MultipartForm.Value)
		}
	case binding.MIMEPOSTForm:
		body = ctx.Request.PostForm
	}
	return query, body
}

// decodeRequestExtras builds the extras document from a non-JSON request.
func decodeRequestExtras(ctx *gin.Context) (map[string]any, error) {
	return buildExtrasFromPairs(formExtrasPairs(ctx))
}

// formExtrasPairs collects decoded parameters from the query channel first and
// then the form-body channel. Keys within one channel are visited in sorted
// order; repeated values of one key keep their wire order, which matters for
// "[]" array appends.
func formExtrasPairs(ctx *gin.Context) []extrasPair {
	query, body := requestFormChannels(ctx)
	var pairs []extrasPair
	appendValues := func(values url.Values) {
		if len(values) == 0 {
			return
		}
		keys := make([]string, 0, len(values))
		for key := range values {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			for _, value := range values[key] {
				pairs = append(pairs, extrasPair{Key: key, Value: value})
			}
		}
	}
	appendValues(query)
	appendValues(body)
	return pairs
}

// rejectDuplicateMessageFields enforces that the scalar message fields
// (message, title, priority, appid) occur at most once across the query and
// form channels. Gin's form binding silently keeps the first value of a
// repeated scalar, which would let parameter pollution change the message
// without any error.
func rejectDuplicateMessageFields(ctx *gin.Context) error {
	query, body := requestFormChannels(ctx)
	counts := make(map[string]int)
	add := func(values url.Values) {
		for key, values := range values {
			if isReservedMessageField(key) {
				counts[key] += len(values)
			}
		}
	}
	add(query)
	add(body)
	keys := make([]string, 0, len(counts))
	for key := range counts {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if counts[key] > 1 {
			return fmt.Errorf("invalid message parameter %q: it must be provided exactly once", key)
		}
	}
	return nil
}

func isReservedMessageField(key string) bool {
	switch key {
	case "message", "title", "priority", "appid":
		return true
	default:
		return false
	}
}

// rejectExtrasInJSONQuery rejects extras-encoding parameters carried on the
// query string of an application/json request. JSON requests must carry extras
// in the JSON body; mixing encodings would make the source of truth ambiguous.
func rejectExtrasInJSONQuery(ctx *gin.Context) error {
	for key := range ctx.Request.URL.Query() {
		if len(key) > maxExtrasKeyLength {
			return errors.New("invalid extras: parameter name too long")
		}
		steps, rootJSON, err := parseExtrasKey(key)
		if err != nil {
			return err
		}
		if rootJSON || len(steps) > 0 {
			return errors.New("invalid extras: extras for application/json requests must be sent in the JSON body")
		}
	}
	return nil
}

// buildExtrasFromPairs parses the parameter pairs and constructs the strict
// extras tree. It returns nil when no extras-encoding parameter is present.
func buildExtrasFromPairs(pairs []extrasPair) (map[string]any, error) {
	if len(pairs) > maxExtrasParamCount {
		return nil, fmt.Errorf("invalid extras: too many parameters (limit %d)", maxExtrasParamCount)
	}
	tree := newExtrasTree()
	sawPath := false
	jsonRoots := 0
	for _, pair := range pairs {
		if len(pair.Key) > maxExtrasKeyLength {
			return nil, errors.New("invalid extras: parameter name too long")
		}
		steps, rootJSON, err := parseExtrasKey(pair.Key)
		if err != nil {
			return nil, err
		}
		switch {
		case rootJSON:
			jsonRoots++
			if jsonRoots > 1 {
				return nil, fmt.Errorf("invalid extras at %q: duplicate extras parameter", extrasRootName)
			}
			if err := tree.insertJSONRoot(pair.Value); err != nil {
				return nil, err
			}
		case len(steps) > 0:
			sawPath = true
			if len(steps) > maxExtrasPathDepth {
				return nil, fmt.Errorf("invalid extras at %q: path depth exceeds %d segments", renderSteps(steps), maxExtrasPathDepth)
			}
			if err := tree.insert(steps, pair.Value); err != nil {
				return nil, err
			}
		}
	}
	if jsonRoots > 0 && sawPath {
		return nil, errors.New("invalid extras: cannot combine the \"extras\" JSON parameter with nested extras parameters")
	}
	if !sawPath && jsonRoots == 0 {
		return nil, nil
	}
	built, err := tree.root.build()
	if err != nil {
		return nil, err
	}
	extras, ok := built.(map[string]any)
	if !ok {
		return nil, errors.New("invalid extras: top-level extras must be an object")
	}
	return extras, nil
}

// parseExtrasKey classifies a decoded parameter key.
//
// It returns the parsed path. rootJSON is true for the bare "extras" key whose
// value is a JSON-encoded extras object. A nil path with rootJSON=false means
// the key is an ordinary message parameter and must be ignored by the extras
// parser.
func parseExtrasKey(key string) (path []extrasStep, rootJSON bool, err error) {
	if key == extrasRootName {
		return nil, true, nil
	}

	rest := key
	rooted := false
	if strings.HasPrefix(key, extrasRootName+"[") || strings.HasPrefix(key, extrasRootName+".") {
		rooted = true
		rest = key[len(extrasRootName):]
	}

	steps, err := tokenizeExtrasPath(rest)
	if err != nil {
		return nil, false, fmt.Errorf("invalid extras key %q: %w", key, err)
	}
	if rooted {
		if len(steps) == 0 {
			return nil, false, fmt.Errorf("invalid extras key %q: missing path segments after %s", key, extrasRootName)
		}
		return steps, false, nil
	}

	// Direct namespace path (gotify/server#185): the first segment is the
	// extras map key and uses the "<namespace>::<action>" naming convention.
	if len(steps) == 0 || steps[0].append || steps[0].numeric || !strings.Contains(steps[0].name, "::") {
		return nil, false, nil
	}
	return steps, false, nil
}

// tokenizeExtrasPath splits a path remainder into segments. Dot separators and
// bracketed segments are both supported and may be mixed.
func tokenizeExtrasPath(path string) ([]extrasStep, error) {
	var steps []extrasStep
	i := 0
	n := len(path)
	// The "extras." prefix leaves a leading dot; consume exactly one.
	if strings.HasPrefix(path, ".") {
		i = 1
	}
	for i < n {
		switch path[i] {
		case '.':
			i++
			if i >= n || path[i] == '.' || path[i] == '[' {
				return nil, errors.New("empty path segment")
			}
		case '[':
			step, next, err := readBracketStep(path, i)
			if err != nil {
				return nil, err
			}
			steps = append(steps, step)
			i = next
		default:
			start := i
			for i < n && path[i] != '.' && path[i] != '[' {
				i++
			}
			name, err := unescapePathSegment(path[start:i])
			if err != nil {
				return nil, err
			}
			if name == "" {
				return nil, errors.New("empty path segment")
			}
			steps = append(steps, makeStep(name))
		}
	}
	return steps, nil
}

// readBracketStep reads one "[segment]" bracket starting at open. Backslash
// escapes inside brackets are decoded while scanning.
func readBracketStep(path string, open int) (extrasStep, int, error) {
	var content strings.Builder
	i := open + 1
	for i < len(path) {
		c := path[i]
		if c == '\\' && i+1 < len(path) {
			next := path[i+1]
			switch next {
			case ']', '[', '.', '\\':
				content.WriteByte(next)
				i += 2
				continue
			default:
				return extrasStep{}, 0, fmt.Errorf("invalid escape sequence \"\\%c\"", next)
			}
		}
		if c == ']' {
			if content.Len() == 0 {
				return extrasStep{append: true}, i + 1, nil
			}
			return makeStep(content.String()), i + 1, nil
		}
		content.WriteByte(c)
		i++
	}
	return extrasStep{}, 0, errors.New("unterminated \"[\" segment")
}

// unescapePathSegment decodes the limited backslash escape set used in bare
// (dot-delimited) segments.
func unescapePathSegment(segment string) (string, error) {
	if !strings.ContainsRune(segment, '\\') {
		return segment, nil
	}
	var b strings.Builder
	for i := 0; i < len(segment); i++ {
		if segment[i] == '\\' {
			if i+1 >= len(segment) {
				return "", errors.New("trailing backslash in path segment")
			}
			switch segment[i+1] {
			case ']', '[', '.', '\\':
				b.WriteByte(segment[i+1])
				i++
			default:
				return "", fmt.Errorf("invalid escape sequence \"\\%c\"", segment[i+1])
			}
			continue
		}
		b.WriteByte(segment[i])
	}
	return b.String(), nil
}

// makeStep converts a literal segment text into a map or numeric index step.
func makeStep(name string) extrasStep {
	if isAllDigits(name) {
		if index, err := strconv.Atoi(name); err == nil {
			return extrasStep{name: name, index: index, numeric: true}
		}
	}
	return extrasStep{name: name}
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// renderSteps renders a path for error messages in bracket/dot notation. It
// never includes parameter values or request metadata.
func renderSteps(steps []extrasStep) string {
	var b strings.Builder
	for i, step := range steps {
		switch {
		case step.append:
			b.WriteString("[]")
		case step.numeric:
			fmt.Fprintf(&b, "[%d]", step.index)
		default:
			if i > 0 {
				b.WriteByte('.')
			}
			b.WriteString(step.name)
		}
	}
	return b.String()
}

// exNode is a node of the strict extras tree.
type exNodeKind int

const (
	exUnset exNodeKind = iota
	exMap
	exArray
	exLeaf
)

type exNode struct {
	kind  exNodeKind
	m     map[string]*exNode
	order []string
	a     []*exNode
	leaf  any
}

type extrasTree struct {
	root *exNode
}

func newExtrasTree() *extrasTree {
	return &extrasTree{root: &exNode{kind: exMap, m: map[string]*exNode{}}}
}

var errExtrasShapeConflict = errors.New("path conflicts with an existing scalar or container")

func (n *exNode) ensureMap() (*exNode, error) {
	switch n.kind {
	case exUnset:
		n.kind = exMap
		n.m = map[string]*exNode{}
		return n, nil
	case exMap:
		return n, nil
	default:
		return nil, errExtrasShapeConflict
	}
}

func (n *exNode) ensureArray() (*exNode, error) {
	switch n.kind {
	case exUnset:
		n.kind = exArray
		return n, nil
	case exArray:
		return n, nil
	default:
		return nil, errExtrasShapeConflict
	}
}

// insert places one decoded parameter value at path.
func (t *extrasTree) insert(path []extrasStep, value string) error {
	cur := t.root
	for i, step := range path {
		last := i == len(path)-1
		pathLabel := renderSteps(path)
		switch {
		case step.append:
			arr, err := cur.ensureArray()
			if err != nil {
				return fmt.Errorf("invalid extras at %q: %w", pathLabel, err)
			}
			if last {
				arr.a = append(arr.a, &exNode{kind: exLeaf, leaf: value})
			} else {
				next := &exNode{}
				arr.a = append(arr.a, next)
				cur = next
			}
		case step.numeric:
			arr, err := cur.ensureArray()
			if err != nil {
				return fmt.Errorf("invalid extras at %q: %w", pathLabel, err)
			}
			for len(arr.a) <= step.index {
				arr.a = append(arr.a, &exNode{})
			}
			target := arr.a[step.index]
			if last {
				switch target.kind {
				case exLeaf:
					return fmt.Errorf("invalid extras at %q: duplicate assignment to the same path", pathLabel)
				case exUnset:
					target.kind = exLeaf
					target.leaf = value
				default:
					return fmt.Errorf("invalid extras at %q: %w", pathLabel, errExtrasShapeConflict)
				}
			} else {
				if target.kind == exLeaf {
					return fmt.Errorf("invalid extras at %q: %w", pathLabel, errExtrasShapeConflict)
				}
				cur = target
			}
		default:
			m, err := cur.ensureMap()
			if err != nil {
				return fmt.Errorf("invalid extras at %q: %w", pathLabel, err)
			}
			child, exists := m.m[step.name]
			if !exists {
				child = &exNode{}
				m.m[step.name] = child
				m.order = append(m.order, step.name)
			}
			if last {
				switch child.kind {
				case exLeaf:
					return fmt.Errorf("invalid extras at %q: duplicate assignment to the same path", pathLabel)
				case exUnset:
					child.kind = exLeaf
					child.leaf = value
				default:
					return fmt.Errorf("invalid extras at %q: %w", pathLabel, errExtrasShapeConflict)
				}
			} else {
				if child.kind == exLeaf {
					return fmt.Errorf("invalid extras at %q: %w", pathLabel, errExtrasShapeConflict)
				}
				cur = child
			}
		}
	}
	return nil
}

// insertJSONRoot merges a bare "extras=<json object>" parameter into the tree.
func (t *extrasTree) insertJSONRoot(raw string) error {
	var value any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return fmt.Errorf("invalid extras parameter %q: value must be a JSON object: %v", extrasRootName, err)
	}
	object, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("invalid extras parameter %q: value must be a JSON object", extrasRootName)
	}
	return t.root.insertJSONValue(object)
}

func (n *exNode) insertJSONValue(value any) error {
	switch typed := value.(type) {
	case map[string]any:
		m, err := n.ensureMap()
		if err != nil {
			return fmt.Errorf("invalid extras: %w", err)
		}
		for key, childValue := range typed {
			child, exists := m.m[key]
			if !exists {
				child = &exNode{}
				m.m[key] = child
				m.order = append(m.order, key)
			}
			if err := child.insertJSONValue(childValue); err != nil {
				return err
			}
		}
	case []any:
		arr, err := n.ensureArray()
		if err != nil {
			return fmt.Errorf("invalid extras: %w", err)
		}
		arr.a = make([]*exNode, len(typed))
		for i, childValue := range typed {
			child := &exNode{}
			arr.a[i] = child
			if err := child.insertJSONValue(childValue); err != nil {
				return err
			}
		}
	default:
		if n.kind == exLeaf {
			return errors.New("invalid extras: duplicate assignment to the same path")
		}
		n.kind = exLeaf
		n.leaf = value
	}
	return nil
}

// build converts the tree into plain Go values suitable for
// model.CreateMessage.Extras and JSON marshaling.
func (n *exNode) build() (any, error) {
	switch n.kind {
	case exLeaf:
		return n.leaf, nil
	case exMap:
		result := make(map[string]any, len(n.order))
		for _, key := range n.order {
			value, err := n.m[key].build()
			if err != nil {
				return nil, err
			}
			result[key] = value
		}
		return result, nil
	case exArray:
		result := make([]any, len(n.a))
		for i, element := range n.a {
			if element.kind == exUnset {
				return nil, fmt.Errorf("invalid extras: missing array element at index %d", i)
			}
			value, err := element.build()
			if err != nil {
				return nil, err
			}
			result[i] = value
		}
		return result, nil
	default:
		return nil, errors.New("invalid extras: empty path")
	}
}
