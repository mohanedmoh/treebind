//go:build footprint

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

package footprint

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	mathrand "math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mohanedmoh/treebind/internal/agent/status"
)

// repository is a repository that the agent syncs with, generated with files of random text.
type repository struct {
	name string
	// files are spread over dirs directories, and a file has from half to one and a half times size bytes.
	files, dirs, size int
	// commits are the commits after the first, each of which edits a line in perCommit files.
	commits, perCommit int
}

var repositories = []repository{
	{name: "small", files: 100, dirs: 5, size: 4 << 10, commits: 10, perCommit: 10},
	{name: "large", files: 20000, dirs: 200, size: 5 << 10, commits: 10, perCommit: 200},
}

// The agent's settings are the defaults of the CRD, and its paths those of the sync pod (internal/controller/statefulset.go).
const (
	keyFile       = "/etc/treebind/ssh/id_ed25519"
	knownHostFile = "/etc/treebind/known-hosts/known_hosts"
	keysFile      = "/etc/treebind/status/jwks.json"
	issuer        = "https://kubernetes.default.svc.cluster.local"
	audience      = "treebind.example.org/footprint/footprint"
	subject       = "system:serviceaccount:treebind-system:treebind-controller-manager"
	// tail is how long a phase of a sync goes on after the change has arrived, for what the agent does after it.
	tail = 5 * time.Second
)

// TestAgent measures the agent of a Treebind that syncs in both directions, with each repository: its first checkout, a time
// without changes, a pull of a commit that changes files, and a commit and a push of files that the application wrote.
func TestAgent(t *testing.T) {
	dir := t.TempDir()
	setup := agentSetup{binary: build(t, dir, "./cmd/agent"), image: baseImage(t, true)}
	setup.address, setup.key, setup.knownHosts = startSSHD(t, dir)
	setup.jwks, setup.token = signToken(t, dir)
	setup.passwd = writePasswd(t, dir, setup)
	for _, repo := range repositories {
		t.Run(repo.name, func(t *testing.T) {
			s := newSeed(t, filepath.Join(dir, repo.name), repo)
			tab := newTable(fmt.Sprintf("The agent, %s repository: %s; memory limit %s", repo.name, s.describe(t), agentMemory),
				wallColumn, cpuColumn, ownColumn, millicoresColumn, workingSetColumn, anonColumn, treeColumn, mainColumn,
				meanMainColumn, processesColumn)
			for range runs {
				measureAgent(t, setup, s, tab)
			}
			tab.print(os.Stdout)
		})
	}
}

// agentSetup is what every run of the agent shares.
type agentSetup struct {
	binary, image string
	// address is the ssh:// address of the server, before the path of a repository.
	address, key, knownHosts, jwks, token, passwd string
}

func measureAgent(t *testing.T, setup agentSetup, s *seed, tab *table) {
	// Each run starts from the repository as it was generated, without what the runs before it pushed.
	s.reset(t)
	volume := t.TempDir()
	endpoint := "127.0.0.1:" + strconv.Itoa(freePort(t))
	variables := []string{
		"TREEBIND_NAME=footprint", "TREEBIND_NAMESPACE=footprint", "TREEBIND_POD_NAME=footprint-sync-0",
		"TREEBIND_MOUNT_PATH=/work", "TREEBIND_REPO_URL=" + setup.address + s.bare, "TREEBIND_REPO_BRANCH=main",
		"TREEBIND_SYNC_INTERVAL=30s", "TREEBIND_SYNC_SETTLE_TIME=5s", "TREEBIND_SYNC_DIRECTION=bidirectional",
		"TREEBIND_SSH_KEY_FILE=" + keyFile, "TREEBIND_KNOWN_HOSTS_FILE=" + knownHostFile,
		"TREEBIND_STATUS_ADDR=" + endpoint, "TREEBIND_STATUS_ISSUER=" + issuer, "TREEBIND_STATUS_AUDIENCE=" + audience,
		"TREEBIND_STATUS_SUBJECT=" + subject, "TREEBIND_STATUS_KEYS_FILE=" + keysFile,
		fmt.Sprintf("TREEBIND_TEMPLATE_HASH=%x", sha256.Sum256([]byte(s.bare))),
	}
	options := make([]string, 0, 14+2*len(variables))
	options = append(options, "--entrypoint", "/ko-app/agent", "-v", setup.binary+":/ko-app/agent:ro",
		"-v", setup.passwd+":/etc/passwd:ro", "-v", volume+":/work", "-v", setup.key+":"+keyFile+":ro",
		"-v", setup.knownHosts+":"+knownHostFile+":ro", "-v", setup.jwks+":"+keysFile+":ro")
	for _, variable := range variables {
		options = append(options, "-e", variable)
	}
	uncache(t, setup.binary)
	c := startContainer(t, fmt.Sprintf("treebind-footprint-agent-%d", time.Now().UnixNano()), setup.image, agentMemory, options)
	sampler := newSampler(t, c)
	defer sampler.close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var refused atomic.Int64
	visit(ctx, "http://"+endpoint, setup.token, &refused)

	waitUntil(t, 30*time.Minute, "the first checkout", func() bool {
		logs := c.logs(t)
		if strings.Contains(logs, "check=Checkout outcome=Failed") {
			t.Fatalf("the first checkout failed: %s", logs)
		}
		return strings.Contains(logs, "check=Checkout outcome=Passed")
	})
	tab.add("first checkout", sampler.end())
	if n := countFiles(t, volume); n != s.repo.files {
		t.Fatalf("the first checkout has %d files, not the %d of the %s repository", n, s.repo.files, s.repo.name)
	}
	waitUntil(t, 2*time.Minute, "the first pull", func() bool { return get(ctx, "http://"+endpoint+status.ReadyPath, "") == 200 })

	sampler.begin()
	time.Sleep(idle)
	tab.add("idle", sampler.end())

	marker := s.change(t, files)
	sampler.begin()
	waitUntil(t, 3*time.Minute, "the pull of the change", func() bool {
		data, _ := os.ReadFile(filepath.Join(volume, markerFile))
		return string(data) == marker
	})
	time.Sleep(tail)
	tab.add(fmt.Sprintf("pull of a commit that edits %d files", files), sampler.end())

	sampler.begin()
	written := "local-" + marker
	for i := range files {
		s.write(t, filepath.Join(volume, written, fmt.Sprintf("f%03d.txt", i)))
	}
	waitUntil(t, 3*time.Minute, "the push of the files", func() bool { return s.count(t, written) == files })
	time.Sleep(tail)
	tab.add(fmt.Sprintf("commit and push of %d new files that the application wrote", files), sampler.end())

	tab.add("the agent's own peak over the run (VmHWM)", usage{Main: peakRSS(c.pid)})
	cancel()
	if n := refused.Load(); n > 0 {
		t.Errorf("the agent refused %d calls of the report", n)
	}
	c.stop(t)
}

// visit calls the agent as the kubelet and the operator do, until the context ends: the two probes every 10 seconds from the start,
// as the sync pod has them (internal/controller/statefulset.go), and the report every 30 seconds, as the operator polls it, with a
// token that the agent accepts.
func visit(ctx context.Context, base, token string, refused *atomic.Int64) {
	go every(ctx, 0, 10*time.Second, func() {
		get(ctx, base+status.ReadyPath, "")
		get(ctx, base+status.HealthPath, "")
	})
	go every(ctx, 30*time.Second, 30*time.Second, func() {
		if code := get(ctx, base+status.Path, token); code != http.StatusOK && ctx.Err() == nil {
			refused.Add(1)
		}
	})
}

// every calls a function after a delay and then a period after each call ends, until the context ends.
func every(ctx context.Context, delay, period time.Duration, call func()) {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			call()
			timer.Reset(period)
		}
	}
}

// get returns the status code of a GET, or 0 when it got no answer.
func get(ctx context.Context, url, token string) int {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{Timeout: 2 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		return 0
	}
	defer func() { _ = response.Body.Close() }()
	_, _ = io.Copy(io.Discard, response.Body)
	return response.StatusCode
}

// startSSHD starts an sshd as the user of the test on the loopback, which serves the repositories under their paths to a key of
// its own. It returns the address of the server for a repository's path to follow, the key and the known hosts file for it.
func startSSHD(t *testing.T, dir string) (address, key, knownHosts string) {
	t.Helper()
	sshd, err := exec.LookPath("sshd")
	if err != nil {
		sshd = "/usr/sbin/sshd"
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(dir, "ssh")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"host", "client"} {
		command(t, dir, nil, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "footprint", "-f", name)
	}
	port := freePort(t)
	public := func(name string) string {
		data, err := os.ReadFile(filepath.Join(dir, name+".pub"))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(strings.Fields(string(data))[:2], " ")
	}
	files := map[string]string{
		"authorized_keys": public("client") + "\n",
		"known_hosts":     fmt.Sprintf("[127.0.0.1]:%d %s\n", port, public("host")),
		"sshd_config": fmt.Sprintf("Port %d\nListenAddress 127.0.0.1\nHostKey %s\nPidFile %s\nAuthorizedKeysFile %s\n"+
			"UsePAM no\nPasswordAuthentication no\nKbdInteractiveAuthentication no\nStrictModes no\n", port,
			filepath.Join(dir, "host"), filepath.Join(dir, "sshd.pid"), filepath.Join(dir, "authorized_keys")),
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	daemon := exec.Command(sshd, "-D", "-e", "-f", filepath.Join(dir, "sshd_config"))
	logFile, err := os.Create(filepath.Join(dir, "sshd.log"))
	if err != nil {
		t.Fatal(err)
	}
	daemon.Stderr, daemon.SysProcAttr = logFile, dieWithTheTest()
	if err := daemon.Start(); err != nil {
		t.Fatalf("an OpenSSH server is needed (%s): %v", sshd, err)
	}
	t.Cleanup(func() {
		_ = daemon.Process.Kill()
		_ = daemon.Wait()
		_ = logFile.Close()
	})
	waitUntil(t, 10*time.Second, "sshd listening", func() bool {
		connection, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			_ = connection.Close()
		}
		return err == nil
	})
	return fmt.Sprintf("ssh://%s@127.0.0.1:%d", me.Username, port), filepath.Join(dir, "client"),
		filepath.Join(dir, "known_hosts")
}

// signToken makes a key, writes the key set that the agent checks tokens against, and returns its file and a token signed with
// the key, as the operator's are (RS256, docs/adr/0011).
func signToken(t *testing.T, dir string) (jwks, token string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	encode := base64.RawURLEncoding.EncodeToString
	set, _ := json.Marshal(map[string]any{"keys": []map[string]string{{"kty": "RSA", "kid": "footprint", "use": "sig",
		"alg": "RS256", "n": encode(key.N.Bytes()), "e": encode(big.NewInt(int64(key.E)).Bytes())}}})
	jwks = filepath.Join(dir, "jwks.json")
	if err := os.WriteFile(jwks, set, 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	claims, _ := json.Marshal(map[string]any{"iss": issuer, "sub": subject, "aud": []string{audience},
		"iat": now, "nbf": now - 60, "exp": now + 24*3600})
	signed := encode([]byte(`{"alg":"RS256","kid":"footprint","typ":"JWT"}`)) + "." + encode(claims)
	digest := sha256.Sum256([]byte(signed))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return jwks, signed + "." + encode(signature)
}

// writePasswd writes the passwd file of the sync container with the agent's write-passwd, as the operator's init container does
// for a user that the image does not know (docs/adr/0042): ssh does not run for a user without an entry.
func writePasswd(t *testing.T, dir string, setup agentSetup) string {
	t.Helper()
	command(t, "", nil, "docker", "run", "--rm", "--network", "none", "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		"-v", setup.binary+":/ko-app/agent:ro", "-v", dir+":/out", "--entrypoint", "/ko-app/agent", setup.image,
		"write-passwd", "/out/passwd")
	return filepath.Join(dir, "passwd")
}

// markerFile is the file that a change of the remote writes, with a value of its own, to tell when the pull has brought it.
const markerFile = "footprint-marker"

// seed is the clone from which a repository is made and changed, the bare repository that the sshd serves, and a copy of it as it
// was made, from which each run starts.
type seed struct {
	repo                 repository
	work, bare, pristine string
	random               *mathrand.Rand
	env                  []string
}

func newSeed(t *testing.T, dir string, repo repository) *seed {
	t.Helper()
	s := &seed{repo: repo, work: dir, bare: dir + ".git", pristine: dir + ".pristine.git",
		random: mathrand.New(mathrand.NewPCG(1, uint64(repo.files))),
		// The configuration of the user and of the machine is not read, so that a hook or a signing key never runs.
		env: append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
			"GIT_AUTHOR_NAME=footprint", "GIT_AUTHOR_EMAIL=footprint@example.org",
			"GIT_COMMITTER_NAME=footprint", "GIT_COMMITTER_EMAIL=footprint@example.org")}
	command(t, "", s.env, "git", "init", "-q", "-b", "main", s.work)
	for i := range repo.files {
		s.write(t, s.path(i))
	}
	s.commit(t)
	for range repo.commits {
		// Files of their own, so that each commit edits perCommit of them.
		for _, i := range s.random.Perm(repo.files)[:repo.perCommit] {
			s.edit(t, s.path(i))
		}
		s.commit(t)
	}
	command(t, "", s.env, "git", "init", "-q", "--bare", "-b", "main", s.pristine)
	command(t, s.work, s.env, "git", "push", "-q", s.pristine, "main")
	return s
}

// reset makes the bare repository that the sshd serves a copy of the one that was made, and checks that it has the files and the
// commits that the tables state.
func (s *seed) reset(t *testing.T) {
	t.Helper()
	if err := os.RemoveAll(s.bare); err != nil {
		t.Fatal(err)
	}
	command(t, "", nil, "cp", "-a", s.pristine, s.bare)
	commits := command(t, "", s.env, "git", "--git-dir", s.bare, "rev-list", "--count", "main")
	if files := s.count(t, ""); commits != strconv.Itoa(s.repo.commits+1) || files != s.repo.files {
		t.Fatalf("the %s repository has %s commits and %d files, not %d and %d", s.repo.name, commits, files, s.repo.commits+1,
			s.repo.files)
	}
}

// countFiles is how many files a checkout has, without the agent's own directory.
func countFiles(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case entry.IsDir() && entry.Name() == ".treebind":
			return filepath.SkipDir
		case entry.Type().IsRegular():
			n++
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (s *seed) path(i int) string {
	return filepath.Join(s.work, fmt.Sprintf("d%03d", i%s.repo.dirs), fmt.Sprintf("f%05d.txt", i))
}

// letters are what the text of a file is made of. Text of them packs to about three quarters of its size, as zlib finds little
// in random text, and has none of the characters that the rules of the secret scan look for around a key.
const letters = "abcdefghijklmnopqrstuvwxyz0123456789 "

// write writes a file of random text, in lines of 64 characters, of from half to one and a half times the size of the repository.
func (s *seed) write(t *testing.T, path string) {
	t.Helper()
	text := make([]byte, s.repo.size/2+s.random.IntN(s.repo.size))
	for i := range text {
		text[i] = letters[s.random.IntN(len(letters))]
		if i%64 == 63 {
			text[i] = '\n'
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, text, 0o644); err != nil {
		t.Fatal(err)
	}
}

// edit writes one line of a file again, as an edit of a text file does, so that Git can store the new version as a delta of the
// one before.
func (s *seed) edit(t *testing.T, path string) {
	t.Helper()
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	start := 64 * s.random.IntN((len(text)+63)/64)
	for i := start; i < min(start+63, len(text)); i++ {
		text[i] = letters[s.random.IntN(len(letters))]
	}
	if err := os.WriteFile(path, text, 0o644); err != nil {
		t.Fatal(err)
	}
}

func (s *seed) commit(t *testing.T) {
	t.Helper()
	command(t, s.work, s.env, "git", "add", "-A")
	command(t, s.work, s.env, "git", "commit", "-q", "-m", "footprint")
}

// change commits an edit of a line in each of a number of files, spread over the directories, and a new marker, on top of what
// the remote has, pushes it, and returns the marker.
func (s *seed) change(t *testing.T, files int) string {
	t.Helper()
	command(t, s.work, s.env, "git", "fetch", "-q", s.bare, "main")
	command(t, s.work, s.env, "git", "reset", "-q", "--hard", "FETCH_HEAD")
	step := s.repo.files / files
	for i := range files {
		s.edit(t, s.path(i*step+i%step))
	}
	marker := strconv.FormatInt(time.Now().UnixNano(), 10)
	if err := os.WriteFile(filepath.Join(s.work, markerFile), []byte(marker), 0o644); err != nil {
		t.Fatal(err)
	}
	s.commit(t)
	command(t, s.work, s.env, "git", "push", "-q", s.bare, "HEAD:main")
	return marker
}

// count is how many files the branch of the remote has in a directory, or in all of it when the directory is "".
func (s *seed) count(t *testing.T, dir string) int {
	t.Helper()
	args := []string{"--git-dir", s.bare, "ls-tree", "-r", "--name-only", "main"}
	if dir != "" {
		args = append(args, "--", dir+"/")
	}
	return len(strings.Fields(command(t, "", s.env, "git", args...)))
}

// describe says how large the repository is: its files and their bytes, and the objects and the pack of the remote.
func (s *seed) describe(t *testing.T) string {
	t.Helper()
	var total int64
	for i := range s.repo.files {
		info, err := os.Stat(s.path(i))
		if err != nil {
			t.Fatal(err)
		}
		total += info.Size()
	}
	objects := map[string]int64{}
	for line := range strings.Lines(command(t, "", s.env, "git", "--git-dir", s.pristine, "count-objects", "-v")) {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), ": "); ok {
			objects[key], _ = strconv.ParseInt(value, 10, 64)
		}
	}
	return fmt.Sprintf("%d files of %.1f MiB in %d directories, %d commits, %d objects in a pack of %.1f MiB", s.repo.files,
		mebibytes(total), s.repo.dirs, s.repo.commits+1, objects["in-pack"]+objects["count"],
		mebibytes(objects["size-pack"]<<10))
}
