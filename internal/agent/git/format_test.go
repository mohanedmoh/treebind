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

package git

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// formats are the two, each with the length of an id in it.
var formats = map[Format]int{SHA1: 40, SHA256: 64}

func TestTheFormatIsWhatGitSaysAndMakes(t *testing.T) {
	for format, length := range formats {
		t.Run(string(format), func(t *testing.T) {
			r := newRepo(t, outsideWork)
			if err := os.RemoveAll(r.gitDir); err != nil {
				t.Fatal(err)
			}
			r.plain("init", "-q", "--template=", "--object-format="+string(format))
			runner := r.runner(func(o *Options) { o.VerifyGitDir = true })

			if got, err := runner.Format(); err != nil || got != format {
				t.Errorf("Format = %q, %v, want %q", got, err, format)
			}
			empty := strings.TrimSpace(r.plain("hash-object", "-t", "tree", "/dev/null"))
			if format.EmptyTree() != empty || len(empty) != length || FormatOf(empty) != format {
				t.Errorf("the empty tree is %q of the format %q, and Git says %q", format.EmptyTree(), FormatOf(empty), empty)
			}
			if size := format.New().Size() * 2; size != length {
				t.Errorf("an id has %d digits, want %d", size, length)
			}
			// Every command runs with the attributes of an empty tree, which Git refuses under a name of the other format.
			r.write(fileA, "a\n")
			for _, args := range [][]string{{cmdStatus, flagPorcelain}, stage(fileA), {cmdStatus, flagPorcelain}} {
				if _, err := runner.Run(context.Background(), args...); err != nil {
					t.Error(err)
				}
			}
		})
	}
}

func TestACommandReadsNoAttributesInARepositoryOfEitherFormat(t *testing.T) {
	for format := range formats {
		t.Run(string(format), func(t *testing.T) {
			dir := tempDir(t)
			if err := os.MkdirAll(filepath.Join(dir, "gitdir"), 0o700); err != nil {
				t.Fatal(err)
			}
			config := "[core]\n\trepositoryformatversion = 1\n[extensions]\n\tobjectformat = " + string(format) + "\n"
			if err := os.WriteFile(filepath.Join(dir, "gitdir", "config"), []byte(config), 0o600); err != nil {
				t.Fatal(err)
			}

			out, err := fakeGit(t, dir, `echo "$GIT_ATTR_SOURCE"`).Run(context.Background(), cmdStatus)

			if got := strings.TrimSpace(string(out.Stdout)); err != nil || got != format.EmptyTree() {
				t.Errorf("the attributes are read from %q, %v, want the empty tree %s", got, err, format.EmptyTree())
			}
		})
	}
}

// Each of them reads the header of its own signature, and a commit that has only the other's is unsigned for Git.
func TestTheSignatureOfACommitIsInTheHeaderOfTheFormat(t *testing.T) {
	headers := map[Format]string{SHA1: "gpgsig", SHA256: "gpgsig-sha256"}
	for format := range formats {
		for of, header := range headers {
			commit := "tree " + format.EmptyTree() + "\n" + header + " " + sshSignatureStart + "\n abcd\n\nmessage\n"

			kind, block := signatureOf([]byte(commit), format)

			want := noSignature
			if of == format {
				want = sshSignature
			}
			if kind != want || (len(block) > 0) != (of == format) {
				t.Errorf("a commit of %s with the header %s has the signature %d with the block %q, want %d", format, header, kind, block, want)
			}
		}
	}
	if !slices.Equal([]Format{FormatOf(""), FormatOf("main")}, []Format{SHA1, SHA1}) {
		t.Error("what is no id has another format than SHA-1")
	}
}

// A repository that has a commit says its format with the id. This is about the one that has none.
func TestAnEmptyRepositorySaysItsFormat(t *testing.T) {
	for format := range formats {
		t.Run(string(format), func(t *testing.T) {
			r := newRepo(t, outsideWork)
			empty := filepath.Join(r.root, "empty.git")
			if out, err := exec.Command(r.git, "init", "-q", "--bare", "--object-format="+string(format), empty).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			program, _ := r.fakeSSH()
			var asked []error
			runner := r.runner(func(o *Options) {
				o.SSH.Program = program
				o.Asked = func(err error) { asked = append(asked, err) }
			})

			got, err := runner.FormatOfEmpty(context.Background(), "ssh://localhost"+empty)

			if got != format || err != nil {
				t.Errorf("the format is %q, %v, want %q", got, err, format)
			}
			// The refusal that says it is the expected answer, and must not read as a host that cannot be reached.
			if len(asked) > 0 {
				t.Errorf("the hook for the calls to the host was told %v, want nothing", asked)
			}
		})
	}
}

// What a host that did not answer is taken for would be the format of the checkout for good.
func TestAnEmptyRepositoryThatDoesNotAnswerHasNoFormat(t *testing.T) {
	r := newRepo(t, outsideWork)
	ssh, _ := r.fakeSSH()
	silent := filepath.Join(r.root, "silent", "ssh")
	r.scriptAt(silent, "exec sleep 30")
	f := newTokenFixture(t)
	if out, err := exec.Command(r.git, "init", "-q", "--bare", "--object-format=sha256", filepath.Join(f.served, "empty.git")).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	overHTTPS := strings.TrimSuffix(f.url(), "r.git") + "empty.git"
	// The first answer of the host has the format, so what comes of the second request does not matter.
	f.server.forbidWith(func(req *http.Request) string {
		if req.Method == http.MethodPost {
			return "no"
		}
		return ""
	})
	if got, err := f.runner().FormatOfEmpty(context.Background(), overHTTPS); got != SHA256 || err != nil {
		t.Fatalf("the format of the repository over https is %q, %v, want %q", got, err, SHA256)
	}
	f.server.forbidWith(nil)

	for name, ask := range map[string]func() (Format, error){
		"ssh finds no repository": func() (Format, error) {
			runner := r.runner(func(o *Options) { o.SSH.Program = ssh })
			return runner.FormatOfEmpty(context.Background(), "ssh://localhost"+filepath.Join(r.root, "nowhere.git"))
		},
		"ssh is silent": func() (Format, error) {
			runner := r.runner(func(o *Options) { o.SSH.Program, o.Timeout = silent, 200*time.Millisecond })
			return runner.FormatOfEmpty(context.Background(), "ssh://localhost"+filepath.Join(r.root, "nowhere.git"))
		},
		"https refuses the token": func() (Format, error) {
			f.server.want(tokenRotated)
			defer f.server.want(tokenRight)
			return f.runner().FormatOfEmpty(context.Background(), overHTTPS)
		},
		"https refuses the request": func() (Format, error) {
			f.server.forbidWith(func(*http.Request) string { return "no" })
			return f.runner().FormatOfEmpty(context.Background(), overHTTPS)
		},
	} {
		got, err := ask()
		f.server.forbidWith(nil)
		if err == nil {
			t.Errorf("%s: the format is %q, want an error", name, got)
		}
	}
}

// Without version 2 of the protocol nothing says the format, and a host that words its refusal in its own way may not keep a checkout from
// being made (docs/adr/0109).
func TestAnEmptyRepositoryThatDoesNotSayItsFormatIsTakenForSHA1(t *testing.T) {
	for format := range formats {
		r := newRepo(t, outsideWork)
		empty := filepath.Join(r.root, "empty.git")
		if out, err := exec.Command(r.git, "init", "-q", "--bare", "--object-format="+string(format), empty).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		ssh, _ := r.fakeSSH()
		old := filepath.Join(r.root, "old", "ssh")
		r.scriptAt(old, `unset GIT_PROTOCOL; exec '`+ssh+`' "$@"`)

		got, err := r.runner(func(o *Options) { o.SSH.Program = old }).FormatOfEmpty(context.Background(), "ssh://localhost"+empty)

		if got != SHA1 || err != nil {
			t.Errorf("the format of a repository with %s is %q, %v, want %q", format, got, err, SHA1)
		}
	}
}
