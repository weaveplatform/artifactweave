package catalogue

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// field is one member of an interface the catalogue declares, with the value
// the sample payload gives it.
type field struct {
	name string
	// ts is the member's TypeScript type: a primitive, a shared
	// declaration's name, such a name followed by [], or an index
	// signature written out.
	ts       string
	doc      string
	optional bool
	// sample is the member's sample value; nil takes the sample of the
	// shared declaration ts names (an array of one for Name[]).
	sample any
}

// enumMember is one member of a numeric enum.
type enumMember struct {
	name  string
	value int
}

// declaration is a TypeScript interface (fields), numeric enum (members) or
// type alias (alias, the text after "type Name =").
type declaration struct {
	name    string
	doc     string
	fields  []field
	members []enumMember
	alias   string
	// sample is an alias's sample value; an interface's is built from its
	// fields and an enum's is its first member.
	sample any
}

// typeName finds the capitalised names in a member's type, which are the
// declarations it refers to.
var typeName = regexp.MustCompile(`\b[A-Z][A-Za-z0-9]*\b`)

// render writes d as TypeScript at column zero, so the client's types.ts
// generator, which adds export to a line that starts with interface, enum or
// type, exports it.
func (d declaration) render(b *strings.Builder) {
	if d.doc != "" {
		fmt.Fprintf(b, "/** %s */\n", d.doc)
	}
	switch {
	case d.alias != "":
		fmt.Fprintf(b, "type %s = %s;\n", d.name, d.alias)
	case len(d.members) > 0:
		fmt.Fprintf(b, "enum %s {\n", d.name)
		for _, m := range d.members {
			fmt.Fprintf(b, "  %s = %d,\n", m.name, m.value)
		}
		b.WriteString("}\n")
	default:
		fmt.Fprintf(b, "interface %s {\n", d.name)
		for _, f := range d.fields {
			if f.doc != "" {
				fmt.Fprintf(b, "  /** %s */\n", f.doc)
			}
			optional := ""
			if f.optional {
				optional = "?"
			}
			fmt.Fprintf(b, "  %s%s: %s;\n", f.name, optional, f.ts)
		}
		b.WriteString("}\n")
	}
}

// references returns the shared declarations d refers to, directly or
// through each other, in the order they are first named.
func (d declaration) references() []string {
	var out []string
	var walk func(declaration)
	walk = func(d declaration) {
		names := typeName.FindAllString(d.alias, -1)
		for _, f := range d.fields {
			names = append(names, typeName.FindAllString(f.ts, -1)...)
		}
		for _, n := range names {
			shared, ok := sharedTypes[n]
			if !ok || slices.Contains(out, n) {
				continue
			}
			out = append(out, n)
			walk(shared)
		}
	}
	walk(d)
	return out
}

// typesDefinitions declares the request, the shared types it uses, the
// response, its status enum and any shared type only the response uses.
func typesDefinitions(request, response declaration, status *declaration) string {
	var b strings.Builder
	emitted := map[string]bool{}
	emit := func(d declaration) {
		if emitted[d.name] {
			return
		}
		emitted[d.name] = true
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		d.render(&b)
	}
	emitWithReferences := func(d declaration) {
		emit(d)
		for _, n := range d.references() {
			emit(sharedTypes[n])
		}
	}
	emitWithReferences(request)
	emitWithReferences(response)
	if status != nil {
		emit(*status)
	}
	return b.String()
}

// samplePayload is the request's sample as indented JSON, its members in the
// order the interface declares them.
func samplePayload(request declaration) string {
	var raw bytes.Buffer
	writeSample(&raw, sampleOf(request))
	var out bytes.Buffer
	if err := json.Indent(&out, raw.Bytes(), "", "  "); err != nil {
		panic(fmt.Sprintf("catalogue: sample of %s is not JSON: %v", request.name, err))
	}
	return out.String()
}

// orderedObject keeps an interface's members in declaration order, which a
// Go map would sort.
type orderedObject []member

type member struct {
	name  string
	value any
}

// sampleOf is d's sample value.
func sampleOf(d declaration) any {
	switch {
	case d.sample != nil:
		return d.sample
	case len(d.members) > 0:
		return d.members[0].value
	}
	obj := make(orderedObject, 0, len(d.fields))
	for _, f := range d.fields {
		obj = append(obj, member{name: f.name, value: fieldSample(f)})
	}
	return obj
}

func fieldSample(f field) any {
	if f.sample != nil {
		return f.sample
	}
	if base, ok := strings.CutSuffix(f.ts, "[]"); ok {
		return []any{sampleOf(mustShared(base))}
	}
	return sampleOf(mustShared(f.ts))
}

// mustShared returns the shared declaration called name. The table is fixed,
// so a member naming no declaration and giving no sample is a fault in it,
// which TestUnitCatalogueSize finds at once.
func mustShared(name string) declaration {
	d, ok := sharedTypes[name]
	if !ok {
		panic("catalogue: no sample and no shared type " + name)
	}
	return d
}

func writeSample(b *bytes.Buffer, v any) {
	switch v := v.(type) {
	case orderedObject:
		b.WriteByte('{')
		for i, m := range v {
			if i > 0 {
				b.WriteByte(',')
			}
			writeJSON(b, m.name)
			b.WriteByte(':')
			writeSample(b, m.value)
		}
		b.WriteByte('}')
	case []any:
		b.WriteByte('[')
		for i, e := range v {
			if i > 0 {
				b.WriteByte(',')
			}
			writeSample(b, e)
		}
		b.WriteByte(']')
	default:
		writeJSON(b, v)
	}
}

func writeJSON(b *bytes.Buffer, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("catalogue: sample %v: %v", v, err))
	}
	b.Write(raw)
}

// pascal turns an action or status family name into a TypeScript type name:
// BEFORE_DOWNLOAD_REQUEST gives BeforeDownloadRequest.
func pascal(name string) string {
	var b strings.Builder
	for word := range strings.SplitSeq(name, "_") {
		if word == "" {
			continue
		}
		b.WriteString(word[:1])
		b.WriteString(strings.ToLower(word[1:]))
	}
	return b.String()
}

// sampleCode is the worker an author starts from: it returns the action's
// result with the outcome that changes nothing.
func sampleCode(a Action, response string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "// A starting point for a worker on %s. %s\n", a.Name, a.Description)
	switch a.Result {
	case ResultStatus:
		statuses := a.Statuses()
		enum := statusEnumName(a.StatusFamily)
		fmt.Fprintf(&b, "// Return %s to let the operation go on, %s to refuse it with your message,\n", statuses[0], statuses[1])
		fmt.Fprintf(&b, "// or %s to let it go on and report your message as a warning.\n", statuses[2])
		fmt.Fprintf(&b, "export default async function worker(context: PlatformContext, data: %s): Promise<%s> {\n",
			a.RequestType, response)
		fmt.Fprintf(&b, "  console.log('%s: %%d characters of input', JSON.stringify(data).length);\n", a.Name)
		b.WriteString("  return {\n")
		fmt.Fprintf(&b, "    status: %s.%s,\n", enum, statuses[0])
		b.WriteString("    message: 'Nothing to object to',\n")
		b.WriteString("  };\n")
	case ResultMessage:
		b.WriteString("// It runs once the operation is done, so what it returns cannot change it.\n")
		fmt.Fprintf(&b, "export default async function worker(context: PlatformContext, data: %s): Promise<%s> {\n",
			a.RequestType, response)
		b.WriteString("  const received = JSON.stringify(data).length;\n")
		fmt.Fprintf(&b, "  return { message: `%s handled ${received} characters of input` };\n", a.Name)
	default:
		b.WriteString("// Whatever it returns is the data of the execute call's answer.\n")
		fmt.Fprintf(&b, "export default async function worker(context: PlatformContext, data: %s) {\n", a.RequestType)
		b.WriteString("  return { echoed: data, at: new Date().toISOString() };\n")
	}
	b.WriteString("}\n")
	return b.String()
}

// statusEnumName names a family's status enum: DownloadStatus for DOWNLOAD,
// and ActionStatus for the bare statuses.
func statusEnumName(family string) string {
	if family == "" {
		return "ActionStatus"
	}
	return pascal(family) + "Status"
}

// statusEnum declares a family's three statuses with their numbers.
func statusEnum(a Action) declaration {
	d := declaration{
		name: statusEnumName(a.StatusFamily),
		doc:  "What the worker decides. The number or the member's name may be returned.",
	}
	for i, s := range a.Statuses() {
		d.members = append(d.members, enumMember{name: s, value: i + 1})
	}
	return d
}
