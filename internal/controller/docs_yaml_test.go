/*
Copyright The Treebind Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/json"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	treebindv1alpha1 "github.com/treebind/treebind/api/v1alpha1"
)

// The pages show Treebinds in many places, and CI runs only the commands of the quickstart and of the worked examples. These
// tests create every Treebind that a page shows, with a server-side dry run against the CRD that the suite installs, so that
// a field that is renamed, or a new rule, cannot leave a page with a manifest that the API server refuses.
//
// What is checked is each document of kind Treebind in a block of yaml or in a here-document of a block of shell, and each
// document that shows only a part of one, which is one that begins at spec: and names no kind. What a reader fills in has
// these rules: the namespace is the reader's, so each one is created in a namespace of the test; a part has no name and
// none of the rest of the spec, so it is put into the smallest Treebind that the CRD takes; and a part that shows an ssh://
// address with no auth has the keys of that Treebind, as the reader's has. Every value is sent as it is written: no page has a
// placeholder such as <version> in a Treebind, and one that the CRD refuses would need a rule here.
//
// docs/adr/ is left out: a decision record is not rewritten when the API changes, and may show a field that was turned down,
// or one that a later decision took away.

// fencedBlock is a fenced block of code of a page.
type fencedBlock struct {
	line  int      // the line of the opening fence, from 1
	lang  string   // the first word after the fence, in lower case
	lines []string // the content, without the indentation of the fence
}

var (
	// openingFence has the indentation, the fence and the info string. A block in an item of a list is indented.
	openingFence = regexp.MustCompile("^([ \t]*)(`{3,}|~{3,})(.*)$")
	// hereDocumentStart finds the delimiter of a here-document, and not of a here-string, <<<.
	hereDocumentStart = regexp.MustCompile(`(?:^|[^<])<<(-?)[ \t]*\\?["']?([A-Za-z_][A-Za-z0-9_]*)`)
	// separatorLine is a line that ends a YAML document and begins the next, with a comment too.
	separatorLine = regexp.MustCompile(`^---([ \t]+#.*)?[ \t]*$`)
	treebindLine  = regexp.MustCompile(`^kind:[ \t]*["']?Treebind["']?[ \t]*(#.*)?$`)
	namesAKind    = regexp.MustCompile(`^(apiVersion|kind):`)
	beginsAtSpec  = regexp.MustCompile(`^spec(\.[A-Za-z0-9]+)*:`)
)

// fencedBlocks are the blocks of a page, by the rules of CommonMark that the pages need: a fence of backticks or tildes,
// closed by one of the same character that is as long at least and is not indented by more than three spaces over the
// opening one.
func fencedBlocks(page string) []fencedBlock {
	var blocks []fencedBlock
	var block *fencedBlock
	var indent, fence string
	for i, line := range strings.Split(page, "\n") {
		line = strings.TrimRight(line, "\r")
		if block == nil {
			match := openingFence.FindStringSubmatch(line)
			// A line of backticks that has a backtick after them is code inside a line of text.
			if match == nil || match[2][0] == '`' && strings.Contains(match[3], "`") {
				continue
			}
			indent, fence = match[1], match[2]
			info := strings.Fields(strings.Trim(strings.TrimSpace(match[3]), "{}."))
			block = &fencedBlock{line: i + 1}
			if len(info) > 0 {
				block.lang = strings.ToLower(info[0])
			}
			continue
		}
		rest := strings.TrimLeft(line, " \t")
		end := strings.TrimRight(rest, " \t")
		if len(line)-len(rest) <= len(indent)+3 && strings.HasPrefix(end, fence) && strings.Trim(end, fence[:1]) == "" {
			blocks = append(blocks, *block)
			block = nil
			continue
		}
		cut := 0
		for cut < len(indent) && cut < len(line) && (line[cut] == ' ' || line[cut] == '\t') {
			cut++
		}
		block.lines = append(block.lines, line[cut:])
	}
	if block != nil {
		blocks = append(blocks, *block)
	}
	return blocks
}

// hereDocuments are the here-documents of a block of shell, each as a block whose line is the one that starts it.
func hereDocuments(block fencedBlock) []fencedBlock {
	var found []fencedBlock
	for i := 0; i < len(block.lines); i++ {
		match := hereDocumentStart.FindStringSubmatch(block.lines[i])
		if match == nil {
			continue
		}
		document := fencedBlock{line: block.line + 1 + i}
		for i++; i < len(block.lines); i++ {
			line := block.lines[i]
			if match[1] == "-" {
				line = strings.TrimLeft(line, "\t")
			}
			if line == match[2] {
				break
			}
			document.lines = append(document.lines, line)
		}
		found = append(found, document)
	}
	return found
}

// docsDocument is a document of a page that is a Treebind, or a part of one.
type docsDocument struct {
	page string // from the root of the repository
	line int    // the line of the fence of the block that holds it
	at   int    // the line where the document begins
	part bool   // the page shows a part of a Treebind, from spec:
	yaml string
}

func (d docsDocument) where() string {
	if d.at > d.line+1 {
		return fmt.Sprintf("%s:%d (the document that begins at line %d)", d.page, d.line, d.at)
	}
	return fmt.Sprintf("%s:%d", d.page, d.line)
}

// treebindDocuments are the Treebinds, and the parts of one, that the blocks of a page show.
func treebindDocuments(page, content string) []docsDocument {
	var found []docsDocument
	for _, block := range fencedBlocks(content) {
		var sources []fencedBlock
		switch block.lang {
		case "", "yaml", "yml":
			sources = []fencedBlock{block}
		case "sh", "bash", "shell":
			sources = hereDocuments(block)
		}
		for _, source := range sources {
			start := 0
			for i := 0; i <= len(source.lines); i++ {
				if i < len(source.lines) && !separatorLine.MatchString(source.lines[i]) {
					continue
				}
				if document, ok := documentOf(source.lines[start:i]); ok {
					document.page, document.line = page, block.line
					document.at += source.line + 1 + start
					found = append(found, document)
				}
				start = i + 1
			}
		}
	}
	return found
}

// documentOf tells whether the lines of a document are a Treebind or a part of one. Its at is the first line that says something,
// from the start of the lines.
func documentOf(lines []string) (docsDocument, bool) {
	first := slices.IndexFunc(lines, func(line string) bool {
		line = strings.TrimSpace(line)
		return line != "" && !strings.HasPrefix(line, "#")
	})
	if first < 0 {
		return docsDocument{}, false
	}
	whole := slices.ContainsFunc(lines, treebindLine.MatchString)
	part := !whole && !slices.ContainsFunc(lines, namesAKind.MatchString) && beginsAtSpec.MatchString(lines[first])
	return docsDocument{at: first, part: part, yaml: strings.Join(lines, "\n")}, whole || part
}

// docsPages are the pages that are read, from the root of the repository: the two README files and the pages of docs/.
func docsPages() ([]string, error) {
	pages := []string{readmeFile, "charts/treebind/README.md"}
	err := fs.WalkDir(os.DirFS(filepath.Join("..", "..")), docsDir, func(path string, entry fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case entry.IsDir() && path == docsDir+"/adr":
			return fs.SkipDir
		case !entry.IsDir() && strings.HasSuffix(path, ".md"):
			pages = append(pages, path)
		}
		return nil
	})
	return pages, err
}

func documentsOfThePages() ([]docsDocument, error) {
	pages, err := docsPages()
	if err != nil {
		return nil, err
	}
	var found []docsDocument
	for _, page := range pages {
		content, err := os.ReadFile(filepath.Join("..", "..", page))
		if err != nil {
			return nil, err
		}
		found = append(found, treebindDocuments(page, string(content))...)
	}
	return found, nil
}

// object is what the document is created as, in the namespace. A key that a document has twice fails here, as kubectl fails it.
func (d docsDocument) object(namespace string) (*unstructured.Unstructured, error) {
	data, err := yaml.YAMLToJSONStrict([]byte(d.yaml))
	if err != nil {
		return nil, err
	}
	object := &unstructured.Unstructured{}
	if err := json.Unmarshal(data, &object.Object); err != nil {
		return nil, err
	}
	if d.part {
		var shown treebindv1alpha1.Treebind
		// A value of the wrong type is left for the API server, which names the field.
		_ = json.Unmarshal(data, &shown)
		if object.Object, err = inSmallestTreebind(object.Object, shown.Spec.Repository); err != nil {
			return nil, err
		}
	}
	object.SetNamespace(namespace)
	return object, nil
}

// inSmallestTreebind puts a part into the smallest Treebind that the CRD takes, so that it adds its own fields and takes none
// away. The CRD takes an ssh:// address only with keys, so a part that shows one and leaves the auth out gets them.
func inSmallestTreebind(part map[string]any, repository treebindv1alpha1.RepositorySpec) (map[string]any, error) {
	base := newTreebind("a-part")
	base.TypeMeta = metav1.TypeMeta{APIVersion: treebindv1alpha1.GroupVersion.String(), Kind: treebindKind}
	if strings.HasPrefix(repository.URL, "ssh://") && repository.Auth == nil {
		base.Spec.Repository.Auth = newSSHAuth()
	}
	object, err := runtime.DefaultUnstructuredConverter.ToUnstructured(base)
	if err != nil {
		return nil, err
	}
	layOver(object, part)
	return object, nil
}

// layOver puts the fields of a part over the base. Maps are merged, and every other value takes the place of the one that
// was there.
func layOver(base, part map[string]any) {
	for key, value := range part {
		below, isMap := base[key].(map[string]any)
		above, alsoMap := value.(map[string]any)
		if isMap && alsoMap {
			layOver(below, above)
			continue
		}
		base[key] = value
	}
}

var _ = Describe("the Treebinds that the pages show", func() {
	var namespace string

	BeforeEach(func() {
		// A namespace of the test, so that a name on a page does not meet the object that another test made.
		made := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "docs-yaml-"}}
		Expect(k8sClient.Create(ctx, made)).To(Succeed())
		namespace = made.Name
	})

	// A dry run goes through the validation of the API server and stores nothing. Strict field validation refuses a field that the
	// CRD does not have, where the default is to drop it and take the object.
	dryRun := func(object client.Object) error {
		return k8sClient.Create(ctx, object, client.DryRunAll, client.FieldValidation(metav1.FieldValidationStrict))
	}

	It("are all taken by the API server", func() {
		documents, err := documentsOfThePages()
		Expect(err).NotTo(HaveOccurred())
		Expect(documents).NotTo(BeEmpty())

		var refused []string
		for _, document := range documents {
			object, err := document.object(namespace)
			if err == nil {
				err = dryRun(object)
			}
			if err != nil {
				what := "a Treebind"
				if document.part {
					what = "a part of a Treebind, as it begins with spec:"
				}
				refused = append(refused, fmt.Sprintf("%s, %s, is refused: %v", document.where(), what, err))
			}
		}
		if len(refused) > 0 {
			Fail(strings.Join(refused, "\n"))
		}
	})

	It("would be refused for a field that the CRD does not have", func() {
		part := docsDocument{part: true, yaml: "spec:\n  sync:\n    intervall: 10s\n"}
		object, err := part.object(namespace)
		Expect(err).NotTo(HaveOccurred())
		err = dryRun(object)
		Expect(apierrors.IsBadRequest(err)).To(BeTrue(), "%v", err)
		Expect(err).To(MatchError(ContainSubstring(`unknown field "spec.sync.intervall"`)))
	})
})

// The finder is held here, with no API server, so that a change of the fences of a page cannot make the check above pass with
// nothing to check.
func TestTheFinderOfTheTreebindsOfThePages(t *testing.T) {
	const (
		whole = "whole"
		part  = "part"
	)
	for name, input := range map[string]struct {
		page string
		want []string // line of the fence, line of the document, and whether it is a part
	}{
		"a block of yaml": {
			"text\n\n```yaml\napiVersion: v1\nkind: Treebind\n```\n", []string{"3 4 " + whole}},
		"several documents, of which two are Treebinds": {
			"```yml\nkind: PersistentVolumeClaim\n---\nkind: Treebind\n--- # the second\n\n# about it\n" +
				"kind: \"Treebind\" # quoted\n---\nkind: Pod\n```\n",
			[]string{"1 4 " + whole, "1 8 " + whole}},
		"a block in a list, which is indented": {
			"1. Apply it:\n\n    ```yaml\n    apiVersion: v1\n    kind: Treebind\n    ```\n\n" +
				"2. Then:\n\n   ~~~yaml\n   kind: Treebind\n   ~~~\n",
			[]string{"3 4 " + whole, "10 11 " + whole}},
		"a block with no language, and one with a title": {
			"```\nkind: Treebind\n```\n``` yaml title=\"a.yaml\"\nkind: Treebind\n```\n", []string{"1 2 " + whole, "4 5 " + whole}},
		"a fence that is longer holds a shorter one as text": {
			"````markdown\n```yaml\nkind: Treebind\n```\n````\n```yaml\nkind: Treebind\n```\n", []string{"6 7 " + whole}},
		"a fence that is indented by four or more does not close the block": {
			"```yaml\nkind: Treebind\nnote: |\n    ```\n```\n```yaml\nkind: Treebind\n```\n", []string{"1 2 " + whole, "6 7 " + whole}},
		"the backticks of code inside a line do not open a block": {
			"```x``` and\n```yaml\nkind: Treebind\n```\n", []string{"2 3 " + whole}},
		"the here-documents of a block of shell": {
			"```sh\nkubectl apply -f - <<'EOF'\nkind: Namespace\n---\nkind: Treebind\nEOF\ncat <<<word\n" +
				"  kubectl create -f - <<-END\n\tkind: Treebind\n\tEND\n```\n",
			[]string{"1 5 " + whole, "1 9 " + whole}},
		"a here-document that is a script, and a command that names the kind": {
			"```sh\nsu git -c sh <<EOF\ngit init\nEOF\nkubectl get treebind\nkind: Treebind\n```\n", nil},
		"a part, from spec": {
			"```yaml\n# the limit\nspec:\n  sync: {}\n```\n", []string{"1 3 " + part}},
		"a spec of another kind, the values of the chart, and the parts of a pod": {
			"```yaml\nkind: PrometheusRule\nspec: {}\n```\n```yaml\nagent:\n  image: {}\n```\n```yaml\ncontainers: []\n```\n", nil},
		"a list and an owner that name the kind": {
			"```yaml\nkind: TreebindList\n```\n```yaml\nkind: Pod\nmetadata:\n  ownerReferences:\n  - kind: Treebind\n```\n", nil},
		"a block of another language": {
			"```text\nkind: Treebind\n```\n", nil},
	} {
		var got []string
		for _, document := range treebindDocuments("page.md", input.page) {
			kind := whole
			if document.part {
				kind = part
			}
			got = append(got, fmt.Sprintf("%d %d %s", document.line, document.at, kind))
		}
		if !slices.Equal(got, input.want) {
			t.Errorf("%s: found %q, want %q", name, got, input.want)
		}
	}

	documents, err := documentsOfThePages()
	if err != nil {
		t.Fatal(err)
	}
	wholeOn := map[string]bool{}
	parts := 0
	for _, document := range documents {
		if document.part {
			parts++
			continue
		}
		wholeOn[document.page] = true
	}
	for _, page := range []string{readmeFile, docsDir + "/quickstart.md"} {
		if !wholeOn[page] {
			t.Errorf("no Treebind is found in %s", page)
		}
	}
	if parts == 0 {
		t.Error("no part of a Treebind is found in the pages")
	}
}
