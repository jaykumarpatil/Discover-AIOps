package giteaadapter_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	giteaadapter "github.com/discover-aiops/aiops/pkg/gitea-adapter"
)

// generateTestCAAndServerCert creates a self-signed ECDSA P-256 Root CA and
// leaf TLS certificate valid for 127.0.0.1 / localhost to test custom CA trust.
func generateTestCAAndServerCert(t *testing.T) (caPEM []byte, serverCert tls.Certificate) {
	t.Helper()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "AIOps Test Root CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create CA cert: %v", err)
	}
	caPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate leaf key: %v", err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "gitea.demo.test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost", "gitea.demo.test"},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caTmpl, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create leaf cert: %v", err)
	}
	leafPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})
	leafKeyDER, err := x509.MarshalECPrivateKey(leafKey)
	if err != nil {
		t.Fatalf("marshal leaf key: %v", err)
	}
	leafKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: leafKeyDER})

	serverCert, err = tls.X509KeyPair(leafPEM, leafKeyPEM)
	if err != nil {
		t.Fatalf("load server keypair: %v", err)
	}
	return caPEM, serverCert
}

func TestCustomCAHTTPClient_TLSValidation(t *testing.T) {
	caPEM, serverCert := generateTestCAAndServerCert(t)

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/version" {
			_, _ = w.Write([]byte(`{"version":"1.22.3"}`))
			return
		}
		if r.URL.Path == "/api/v1/user/repos" {
			_, _ = w.Write([]byte(`[{"id":1,"name":"go-gateway-svc","full_name":"admin/go-gateway-svc","default_branch":"main","owner":{"username":"admin"}}]`))
			return
		}
		http.NotFound(w, r)
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{serverCert}}
	srv.StartTLS()
	defer srv.Close()

	// 1. Untrusted client MUST fail TLS verification (proving InsecureSkipVerify is never true).
	untrustedHTTP, err := giteaadapter.NewCustomCAHTTPClient(nil, 5*time.Second)
	if err != nil {
		t.Fatalf("NewCustomCAHTTPClient(nil): %v", err)
	}
	if _, err := untrustedHTTP.Get(srv.URL + "/api/v1/version"); err == nil {
		t.Fatalf("expected TLS verification error against self-signed CA without caPEM, got nil")
	}

	// 2. Invalid PEM bundle returns ErrInvalidCAPEM.
	if _, err := giteaadapter.NewCustomCAHTTPClient([]byte("not-a-valid-pem"), 5*time.Second); !errors.Is(err, giteaadapter.ErrInvalidCAPEM) {
		t.Fatalf("expected ErrInvalidCAPEM, got %v", err)
	}

	// 3. Trusted custom CA client succeeds over HTTPS and works with Gitea SDK.
	client, err := giteaadapter.NewClient(giteaadapter.Config{
		BaseURL: srv.URL,
		Token:   "secret-pat",
		CAPEM:   caPEM,
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewClient with custom CA failed: %v", err)
	}
	repos, err := client.DiscoverRepos(context.Background())
	if err != nil {
		t.Fatalf("DiscoverRepos over custom-CA HTTPS failed: %v", err)
	}
	if len(repos) != 1 || repos[0].FullName != "admin/go-gateway-svc" {
		t.Fatalf("unexpected repos: %+v", repos)
	}

	// 4. File-based CA loading (simulating mounted aiops-root-ca-pub ConfigMap).
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(caFile, caPEM, 0o600); err != nil {
		t.Fatalf("write temp ca.crt: %v", err)
	}
	ro, err := giteaadapter.NewReadOnlyClient(giteaadapter.Config{
		BaseURL:    srv.URL,
		Token:      "secret-pat",
		CACertFile: caFile,
	})
	if err != nil {
		t.Fatalf("NewReadOnlyClient with CACertFile failed: %v", err)
	}
	// Verify runtime read-only isolation: type-asserting to RepoPROpener MUST fail!
	if _, ok := ro.(giteaadapter.RepoPROpener); ok {
		t.Fatalf("read-only client MUST NOT satisfy RepoPROpener via type assertion")
	}
	reposRO, err := ro.DiscoverRepos(context.Background())
	if err != nil || len(reposRO) != 1 {
		t.Fatalf("ReadOnlyClient DiscoverRepos failed: repos=%+v err=%v", reposRO, err)
	}
}

// fakeGiteaServer is an in-memory HTTP test server faithfully speaking Gitea v1 REST API.
type fakeGiteaServer struct {
	mu               sync.Mutex
	disableDiffPatch bool
	forceMerge409    bool
	createdRepos     []map[string]any
	createdHooks     map[int64]map[string]any
	nextHookID       int64
	branches         map[string]bool
	files            map[string]map[string]string // branch/ref -> path -> content
	commits          map[string]map[string]any    // sha -> commit json
	commitDiffs      map[string]string            // sha -> diff
	prs              map[int64]map[string]any
	prComments       map[int64][]string
	prReviews        map[int64][]map[string]any
	mergeStylesSeen  []string
	nextPR           int64
	labels           []map[string]any
	tags             []map[string]any
	statuses         map[string][]map[string]any
	fileOps          []string // records POST/PUT/DELETE contents operations
}

func newFakeGiteaServer() *fakeGiteaServer {
	return &fakeGiteaServer{
		createdHooks: make(map[int64]map[string]any),
		nextHookID:   10,
		branches:     map[string]bool{"main": true, "stage": true},
		files: map[string]map[string]string{
			"main": {
				"README.md":        "# go-gateway-svc\n",
				"openapi.yaml":     "openapi: 3.0.3\ninfo:\n  version: 1.0.0\n",
				"config/app.yaml":  "timeout_ms: 800\n",
				"extra-added.yaml": "added: true\n",
			},
			"stage": {
				"README.md": "# go-gateway-svc\n",
			},
			"parent1111": {
				"README.md":       "# go-gateway-svc\n",
				"config/app.yaml": "timeout_ms: 500\n",
			},
			"badsha2222": {
				"README.md":        "# go-gateway-svc\n",
				"config/app.yaml":  "timeout_ms: 800\n",
				"extra-added.yaml": "added: true\n",
			},
		},
		commits: map[string]map[string]any{
			"badsha2222": {
				"sha":      "badsha2222",
				"html_url": "https://gitea.demo.test/admin/go-gateway-svc/commit/badsha2222",
				"commit": map[string]any{
					"message": "feat: raise timeout and add extra config",
					"author":  map[string]any{"name": "dev", "email": "dev@demo.test"},
				},
				"parents": []map[string]any{{"sha": "parent1111"}},
				"files": []map[string]any{
					{"filename": "config/app.yaml"},
					{"filename": "extra-added.yaml"},
				},
			},
		},
		commitDiffs: map[string]string{
			"badsha2222": "diff --git a/config/app.yaml b/config/app.yaml\n--- a/config/app.yaml\n+++ b/config/app.yaml\n-timeout_ms: 500\n+timeout_ms: 800\n",
		},
		prs:        make(map[int64]map[string]any),
		prComments: make(map[int64][]string),
		prReviews:  make(map[int64][]map[string]any),
		nextPR:     1,
		labels: []map[string]any{
			{"id": int64(100), "name": "aiops-fix"},
		},
		statuses: make(map[string][]map[string]any),
	}
}

func (f *fakeGiteaServer) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		p := r.URL.Path

		switch {
		case p == "/api/v1/version":
			_, _ = w.Write([]byte(`{"version":"1.22.3"}`))
			return

		case p == "/api/v1/user/repos" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 1, "name": "go-gateway-svc", "full_name": "admin/go-gateway-svc", "default_branch": "main", "owner": map[string]any{"username": "admin"}},
				{"id": 2, "name": "node-orders-svc", "full_name": "admin/node-orders-svc", "default_branch": "main", "owner": map[string]any{"username": "admin"}},
			})
			return

		case (p == "/api/v1/user/repos" || strings.HasPrefix(p, "/api/v1/orgs/") && strings.HasSuffix(p, "/repos")) && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.mu.Lock()
			f.createdRepos = append(f.createdRepos, body)
			f.mu.Unlock()
			owner := "admin"
			if strings.HasPrefix(p, "/api/v1/orgs/") {
				parts := strings.Split(strings.TrimPrefix(p, "/api/v1/orgs/"), "/")
				owner = parts[0]
			}
			name, _ := body["name"].(string)
			autoInit, _ := body["auto_init"].(bool)
			defBranch, _ := body["default_branch"].(string)
			if defBranch == "" {
				defBranch = "main"
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             42,
				"name":           name,
				"full_name":      owner + "/" + name,
				"default_branch": defBranch,
				"empty":          !autoInit,
				"private":        body["private"],
				"owner":          map[string]any{"username": owner},
			})
			return

		case strings.HasPrefix(p, "/api/v1/repos/") && strings.Contains(p, "/contents/"):
			f.handleContents(w, r)
			return

		case strings.HasPrefix(p, "/api/v1/repos/") && strings.HasSuffix(p, "/commits") && r.Method == http.MethodGet:
			f.mu.Lock()
			cm := f.commits["badsha2222"]
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode([]map[string]any{cm})
			return

		case strings.HasPrefix(p, "/api/v1/repos/") && strings.Contains(p, "/git/commits/") && strings.HasSuffix(p, ".diff"):
			sha := strings.TrimSuffix(p[strings.LastIndex(p, "/")+1:], ".diff")
			f.mu.Lock()
			diff, ok := f.commitDiffs[sha]
			f.mu.Unlock()
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(diff))
			return

		case strings.HasPrefix(p, "/api/v1/repos/") && strings.Contains(p, "/git/commits/"):
			sha := p[strings.LastIndex(p, "/")+1:]
			f.mu.Lock()
			cm, ok := f.commits[sha]
			f.mu.Unlock()
			if !ok {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(cm)
			return

		case strings.HasPrefix(p, "/api/v1/repos/") && strings.Contains(p, "/compare/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_commits": 2,
				"commits": []map[string]any{
					{
						"sha":    "aaa111",
						"commit": map[string]any{"message": "feat: add migration"},
						"files":  []map[string]any{{"filename": "migrations/001_init.sql"}, {"filename": "main.go"}},
					},
					{
						"sha":    "bbb222",
						"commit": map[string]any{"message": "fix: update main"},
						"files":  []map[string]any{{"filename": "main.go"}},
					},
				},
			})
			return

		case strings.HasPrefix(p, "/api/v1/repos/") && strings.Contains(p, "/branches"):
			f.handleBranches(w, r)
			return

		case strings.HasPrefix(p, "/api/v1/repos/") && strings.Contains(p, "/hooks"):
			f.handleHooks(w, r)
			return

		case strings.HasPrefix(p, "/api/v1/repos/") && strings.HasSuffix(p, "/labels"):
			f.handleLabels(w, r)
			return

		case strings.HasPrefix(p, "/api/v1/repos/") && strings.Contains(p, "/pulls"):
			f.handlePulls(w, r)
			return

		case strings.HasPrefix(p, "/api/v1/repos/") && strings.Contains(p, "/issues/") && strings.HasSuffix(p, "/comments") && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			prNum := parseIDBeforeSuffix(p, "/issues/", "/comments")
			f.mu.Lock()
			f.prComments[prNum] = append(f.prComments[prNum], fmt.Sprint(body["body"]))
			f.mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "body": body["body"]})
			return

		case strings.HasPrefix(p, "/api/v1/repos/") && strings.HasSuffix(p, "/diffpatch") && r.Method == http.MethodPost:
			f.mu.Lock()
			disabled := f.disableDiffPatch
			f.mu.Unlock()
			if disabled {
				http.NotFound(w, r)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"commit": map[string]any{"sha": "diffpatch9999"},
			})
			return

		case strings.HasPrefix(p, "/api/v1/repos/") && strings.HasSuffix(p, "/tags") && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.mu.Lock()
			f.tags = append(f.tags, body)
			f.mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"name": body["tag_name"]})
			return

		case strings.HasPrefix(p, "/api/v1/repos/") && strings.Contains(p, "/commits/") && strings.HasSuffix(p, "/statuses") && r.Method == http.MethodGet:
			trimmed := strings.TrimSuffix(p, "/statuses")
			sha := trimmed[strings.LastIndex(trimmed, "/")+1:]
			f.mu.Lock()
			list := f.statuses[sha]
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(list)
			return

		case strings.HasPrefix(p, "/api/v1/repos/") && strings.Contains(p, "/statuses/"):
			sha := p[strings.LastIndex(p, "/")+1:]
			if r.Method == http.MethodPost {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				st := map[string]any{
					"id":          len(f.statuses[sha]) + 1,
					"status":      body["state"],
					"context":     body["context"],
					"description": body["description"],
					"target_url":  body["target_url"],
				}
				f.mu.Lock()
				f.statuses[sha] = append(f.statuses[sha], st)
				f.mu.Unlock()
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(st)
				return
			}
			f.mu.Lock()
			list := f.statuses[sha]
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(list)
			return
		}

		http.NotFound(w, r)
	})
}

func (f *fakeGiteaServer) handleContents(w http.ResponseWriter, r *http.Request) {
	idx := strings.Index(r.URL.Path, "/contents/")
	filePath := r.URL.Path[idx+len("/contents/"):]
	ref := r.URL.Query().Get("ref")
	if ref == "" {
		ref = "main"
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	switch r.Method {
	case http.MethodGet:
		branchFiles, ok := f.files[ref]
		if !ok {
			http.NotFound(w, r)
			return
		}
		content, ok := branchFiles[filePath]
		if !ok {
			http.NotFound(w, r)
			return
		}
		encoded := base64.StdEncoding.EncodeToString([]byte(content))
		_ = json.NewEncoder(w).Encode(map[string]any{
			"name":     filepath.Base(filePath),
			"path":     filePath,
			"sha":      "blobsha-" + filePath,
			"type":     "file",
			"encoding": "base64",
			"content":  encoded,
		})
	case http.MethodPost, http.MethodPut:
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		branch, _ := body["branch"].(string)
		if branch == "" {
			branch = "main"
		}
		rawB64, _ := body["content"].(string)
		decoded, _ := base64.StdEncoding.DecodeString(rawB64)
		if f.files[branch] == nil {
			f.files[branch] = make(map[string]string)
		}
		f.files[branch][filePath] = string(decoded)
		f.fileOps = append(f.fileOps, fmt.Sprintf("%s %s@%s", r.Method, filePath, branch))
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"commit": map[string]any{"sha": "newsha-" + filepath.Base(filePath)},
		})
	case http.MethodDelete:
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		branch, _ := body["branch"].(string)
		if branch == "" {
			branch = "main"
		}
		if f.files[branch] != nil {
			delete(f.files[branch], filePath)
		}
		f.fileOps = append(f.fileOps, fmt.Sprintf("DELETE %s@%s", filePath, branch))
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"commit": map[string]any{"sha": "delsha"}})
	}
}

func (f *fakeGiteaServer) handleBranches(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/branches") {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		newBr, _ := body["new_branch_name"].(string)
		oldBr, _ := body["old_branch_name"].(string)
		if oldBr == "" {
			oldBr = "main"
		}
		f.branches[newBr] = true
		f.files[newBr] = make(map[string]string)
		for k, v := range f.files[oldBr] {
			f.files[newBr][k] = v
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"name": newBr})
		return
	}
	if r.Method == http.MethodGet {
		br := r.URL.Path[strings.Index(r.URL.Path, "/branches/")+len("/branches/"):]
		if !f.branches[br] {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"name": br})
	}
}

func (f *fakeGiteaServer) handleHooks(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	switch r.Method {
	case http.MethodGet:
		var out []map[string]any
		for _, h := range f.createdHooks {
			out = append(out, h)
		}
		_ = json.NewEncoder(w).Encode(out)
	case http.MethodPost:
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		id := f.nextHookID
		f.nextHookID++
		body["id"] = id
		f.createdHooks[id] = body
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(body)
	case http.MethodPatch:
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		id := parseTrailingID(r.URL.Path)
		if existing, ok := f.createdHooks[id]; ok {
			existing["config"] = body["config"]
			existing["events"] = body["events"]
			existing["active"] = body["active"]
			_ = json.NewEncoder(w).Encode(existing)
			return
		}
		http.NotFound(w, r)
	case http.MethodDelete:
		id := parseTrailingID(r.URL.Path)
		if _, ok := f.createdHooks[id]; !ok {
			http.NotFound(w, r)
			return
		}
		delete(f.createdHooks, id)
		w.WriteHeader(http.StatusNoContent)
	}
}

func (f *fakeGiteaServer) handleLabels(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if r.Method == http.MethodGet {
		_ = json.NewEncoder(w).Encode(f.labels)
		return
	}
	if r.Method == http.MethodPost {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		lbl := map[string]any{"id": int64(100 + len(f.labels) + 1), "name": body["name"]}
		f.labels = append(f.labels, lbl)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(lbl)
	}
}

func (f *fakeGiteaServer) handlePulls(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	p := r.URL.Path
	switch {
	case strings.HasSuffix(p, "/pulls") && r.Method == http.MethodGet:
		var out []map[string]any
		for _, pr := range f.prs {
			out = append(out, pr)
		}
		_ = json.NewEncoder(w).Encode(out)
	case strings.HasSuffix(p, "/pulls") && r.Method == http.MethodPost:
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		num := f.nextPR
		f.nextPR++
		var lbls []map[string]any
		if rawIDs, ok := body["labels"].([]any); ok {
			for _, idVal := range rawIDs {
				idNum := int64(idVal.(float64))
				for _, l := range f.labels {
					if l["id"].(int64) == idNum {
						lbls = append(lbls, l)
					}
				}
			}
		}
		pr := map[string]any{
			"id":        num,
			"number":    num,
			"title":     body["title"],
			"body":      body["body"],
			"state":     "open",
			"mergeable": true,
			"merged":    false,
			"head":      map[string]any{"ref": body["head"], "sha": "headsha-" + fmt.Sprint(num)},
			"base":      map[string]any{"ref": body["base"], "sha": "basesha"},
			"labels":    lbls,
			"user":      map[string]any{"username": "admin"},
			"html_url":  fmt.Sprintf("https://gitea.demo.test/admin/go-gateway-svc/pulls/%d", num),
		}
		f.prs[num] = pr
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(pr)
	case strings.HasSuffix(p, ".diff") && r.Method == http.MethodGet:
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("diff --git a/openapi.yaml b/openapi.yaml\n-version: 1.0.0\n+version: 2.0.0\n"))
	case strings.HasSuffix(p, "/merge") && r.Method == http.MethodPost:
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if f.forceMerge409 {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"message":"merge conflict"}`))
			return
		}
		prNum := parseIDBeforeSuffix(p, "/pulls/", "/merge")
		style := fmt.Sprint(body["Do"])
		f.mergeStylesSeen = append(f.mergeStylesSeen, style)
		if pr, ok := f.prs[prNum]; ok {
			pr["merged"] = true
			pr["state"] = "closed"
			pr["merge_commit_sha"] = fmt.Sprintf("mergesha-%s-%d", style, prNum)
		}
		w.WriteHeader(http.StatusOK)
	case strings.HasSuffix(p, "/reviews") && r.Method == http.MethodPost:
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		prNum := parseIDBeforeSuffix(p, "/pulls/", "/reviews")
		f.prReviews[prNum] = append(f.prReviews[prNum], body)
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "state": body["event"], "body": body["body"]})
	case r.Method == http.MethodPatch:
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		prNum := parseTrailingID(p)
		if pr, ok := f.prs[prNum]; ok {
			if st, ok := body["state"]; ok {
				pr["state"] = st
			}
			_ = json.NewEncoder(w).Encode(pr)
			return
		}
		http.NotFound(w, r)
	case r.Method == http.MethodGet:
		prNum := parseTrailingID(p)
		if pr, ok := f.prs[prNum]; ok {
			_ = json.NewEncoder(w).Encode(pr)
			return
		}
		http.NotFound(w, r)
	}
}

func parseTrailingID(path string) int64 {
	var id int64
	_, _ = fmt.Sscanf(path[strings.LastIndex(path, "/")+1:], "%d", &id)
	return id
}

func parseIDBeforeSuffix(path, prefix, suffix string) int64 {
	start := strings.Index(path, prefix)
	end := strings.LastIndex(path, suffix)
	if start < 0 || end < 0 || end <= start+len(prefix) {
		return 0
	}
	var id int64
	_, _ = fmt.Sscanf(path[start+len(prefix):end], "%d", &id)
	return id
}

func TestClient_RepoReaderAndPROpener_FullSuite(t *testing.T) {
	fake := newFakeGiteaServer()
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	client, err := giteaadapter.NewClient(giteaadapter.Config{
		BaseURL: srv.URL,
		Token:   "test-token",
	})
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}
	ctx := context.Background()

	// 1. RepoReader methods
	repos, err := client.DiscoverRepos(ctx)
	if err != nil || len(repos) != 2 {
		t.Fatalf("DiscoverRepos: repos=%+v err=%v", repos, err)
	}

	raw, err := client.GetFileContents(ctx, "admin", "go-gateway-svc", "main", "README.md")
	if err != nil || string(raw) != "# go-gateway-svc\n" {
		t.Fatalf("GetFileContents: got %q err=%v", string(raw), err)
	}
	if _, err := client.GetFileContents(ctx, "admin", "go-gateway-svc", "main", "missing.txt"); !errors.Is(err, giteaadapter.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing file, got %v", err)
	}

	commits, err := client.ListCommits(ctx, "admin", "go-gateway-svc", "main", 5)
	if err != nil || len(commits) != 1 || commits[0].SHA != "badsha2222" {
		t.Fatalf("ListCommits: commits=%+v err=%v", commits, err)
	}

	diff, err := client.GetCommitDiff(ctx, "admin", "go-gateway-svc", "badsha2222")
	if err != nil || !strings.Contains(diff, "+timeout_ms: 800") {
		t.Fatalf("GetCommitDiff: diff=%q err=%v", diff, err)
	}

	cmp, err := client.CompareCommits(ctx, "admin", "go-gateway-svc", "parent1111", "badsha2222")
	if err != nil || cmp.TotalCommits != 2 || len(cmp.ChangedFiles) != 2 || cmp.ChangedFiles[1] != "migrations/001_init.sql" {
		t.Fatalf("CompareCommits: cmp=%+v err=%v", cmp, err)
	}

	// 2. CreateBlankRepo — both modes (blank_minimal & blank_empty) + org repo
	minRepo, err := client.CreateBlankRepo(ctx, giteaadapter.CreateBlankRepoOptions{
		Name:        "starter-minimal",
		Description: "minimal repo",
		Mode:        giteaadapter.BlankRepoMinimal,
	})
	if err != nil || minRepo.Empty || minRepo.DefaultBranch != "main" {
		t.Fatalf("CreateBlankRepo(blank_minimal): repo=%+v err=%v", minRepo, err)
	}

	emptyRepo, err := client.CreateBlankRepo(ctx, giteaadapter.CreateBlankRepoOptions{
		Name: "starter-empty",
		Mode: giteaadapter.BlankRepoEmpty,
	})
	if err != nil || !emptyRepo.Empty {
		t.Fatalf("CreateBlankRepo(blank_empty): repo=%+v err=%v", emptyRepo, err)
	}

	customReadmeRepo, err := client.CreateBlankRepo(ctx, giteaadapter.CreateBlankRepoOptions{
		Owner:         "aiops-cache",
		IsOrg:         true,
		Name:          "custom-readme-svc",
		Mode:          giteaadapter.BlankRepoMinimal,
		ReadmeContent: "# Custom Starter\n",
	})
	if err != nil || customReadmeRepo.Empty || customReadmeRepo.Owner != "aiops-cache" {
		t.Fatalf("CreateBlankRepo(custom readme org): repo=%+v err=%v", customReadmeRepo, err)
	}

	// 3. EnsureWebhook (create + idempotent update) & DeleteWebhook
	hookID1, err := client.EnsureWebhook(ctx, "admin", "go-gateway-svc", "https://ui.demo.test/webhooks/gitea", "s1", nil)
	if err != nil || hookID1 <= 0 {
		t.Fatalf("EnsureWebhook create: id=%d err=%v", hookID1, err)
	}
	hookID2, err := client.EnsureWebhook(ctx, "admin", "go-gateway-svc", "https://ui.demo.test/webhooks/gitea", "s2", []string{"push"})
	if err != nil || hookID2 != hookID1 {
		t.Fatalf("EnsureWebhook idempotent update failed: id1=%d id2=%d err=%v", hookID1, hookID2, err)
	}
	if err := client.DeleteWebhook(ctx, "admin", "go-gateway-svc", hookID1); err != nil {
		t.Fatalf("DeleteWebhook failed: %v", err)
	}

	// 4. OpenFixPR with multiple files + labels, ListPullRequests, GetPullRequestDiff, ReviewPullRequest, MergePullRequest (all 3 styles)
	for _, style := range []giteaadapter.MergeStyle{giteaadapter.MergeStyleSquash, giteaadapter.MergeStyleMerge, giteaadapter.MergeStyleRebase} {
		pr, err := client.OpenFixPR(ctx, giteaadapter.OpenFixPROptions{
			Owner:      "admin",
			Repo:       "go-gateway-svc",
			BaseBranch: "main",
			HeadBranch: "aiops/fix-" + string(style),
			Title:      "fix: contract update " + string(style),
			Body:       "Automated sync PR",
			Labels:     []string{"aiops-fix"},
			Files: []giteaadapter.FileChange{
				{Path: "openapi.yaml", Content: []byte("openapi: 3.0.3\ninfo:\n  version: 2.0.0\n")},
				{Path: "docs/note.txt", Content: []byte("generated")},
			},
		})
		if err != nil || pr.Number <= 0 {
			t.Fatalf("OpenFixPR (%s): pr=%+v err=%v", style, pr, err)
		}
		if err := client.ReviewPullRequest(ctx, "admin", "go-gateway-svc", pr.Number, giteaadapter.ReviewStateApprove, "LGTM"); err != nil {
			t.Fatalf("ReviewPullRequest: %v", err)
		}
		prDiff, err := client.GetPullRequestDiff(ctx, "admin", "go-gateway-svc", pr.Number)
		if err != nil || !strings.Contains(prDiff, "version: 2.0.0") {
			t.Fatalf("GetPullRequestDiff: diff=%q err=%v", prDiff, err)
		}
		mergeSHA, err := client.MergePullRequest(ctx, "admin", "go-gateway-svc", pr.Number, style, "Merge "+string(style), "details")
		if err != nil || !strings.Contains(mergeSHA, string(style)) {
			t.Fatalf("MergePullRequest (%s): sha=%q err=%v", style, mergeSHA, err)
		}
	}
	if len(fake.mergeStylesSeen) != 3 || fake.mergeStylesSeen[0] != "squash" || fake.mergeStylesSeen[1] != "merge" || fake.mergeStylesSeen[2] != "rebase" {
		t.Fatalf("unexpected merge styles recorded: %v", fake.mergeStylesSeen)
	}

	// Merge conflict -> ErrMergeConflict
	fake.mu.Lock()
	fake.forceMerge409 = true
	fake.mu.Unlock()
	if _, err := client.MergePullRequest(ctx, "admin", "go-gateway-svc", 1, giteaadapter.MergeStyleSquash, "", ""); !errors.Is(err, giteaadapter.ErrMergeConflict) {
		t.Fatalf("expected ErrMergeConflict on 409, got %v", err)
	}
	fake.mu.Lock()
	fake.forceMerge409 = false
	fake.mu.Unlock()

	// 5. OpenRevertPR (API-only: restores config/app.yaml from parent1111, deletes extra-added.yaml)
	revertPR, err := client.OpenRevertPR(ctx, "admin", "go-gateway-svc", "badsha2222", "main", "SLO burn 18x in stage")
	if err != nil || !strings.Contains(revertPR.Title, "Revert") || revertPR.HeadBranch != "aiops/revert-badsha22" {
		t.Fatalf("OpenRevertPR failed: pr=%+v err=%v", revertPR, err)
	}
	fake.mu.Lock()
	restoredCfg := fake.files["aiops/revert-badsha22"]["config/app.yaml"]
	_, extraStillPresent := fake.files["aiops/revert-badsha22"]["extra-added.yaml"]
	fake.mu.Unlock()
	if restoredCfg != "timeout_ms: 500\n" || extraStillPresent {
		t.Fatalf("revert branch state mismatch: config=%q extraStillPresent=%v", restoredCfg, extraStillPresent)
	}

	// ClosePullRequest with comment
	if err := client.ClosePullRequest(ctx, "admin", "go-gateway-svc", revertPR.Number, "Superseded by newer fix"); err != nil {
		t.Fatalf("ClosePullRequest failed: %v", err)
	}
	prs, err := client.ListPullRequests(ctx, "admin", "go-gateway-svc", "all")
	if err != nil || len(prs) < 4 {
		t.Fatalf("ListPullRequests: count=%d err=%v", len(prs), err)
	}

	// 6. CherryPickToBranch — both native /diffpatch and file-replay fallback
	cpSHA, err := client.CherryPickToBranch(ctx, "admin", "go-gateway-svc", "badsha2222", "stage")
	if err != nil || cpSHA != "diffpatch9999" {
		t.Fatalf("CherryPickToBranch (/diffpatch): sha=%q err=%v", cpSHA, err)
	}
	fake.mu.Lock()
	fake.disableDiffPatch = true
	fake.mu.Unlock()
	cpFallbackSHA, err := client.CherryPickToBranch(ctx, "admin", "go-gateway-svc", "badsha2222", "stage")
	if err != nil || cpFallbackSHA == "" {
		t.Fatalf("CherryPickToBranch (fallback): sha=%q err=%v", cpFallbackSHA, err)
	}
	fake.mu.Lock()
	stageCfg := fake.files["stage"]["config/app.yaml"]
	fake.mu.Unlock()
	if stageCfg != "timeout_ms: 800\n" {
		t.Fatalf("cherry-pick fallback did not write file onto stage: %q", stageCfg)
	}

	// 7. CreateTag & SetCommitStatus + GetCommitChecks
	if err := client.CreateTag(ctx, "admin", "go-gateway-svc", "v1.2.3", "badsha2222", "Release v1.2.3"); err != nil {
		t.Fatalf("CreateTag failed: %v", err)
	}
	if err := client.SetCommitStatus(ctx, "admin", "go-gateway-svc", "badsha2222", giteaadapter.CommitStatusInput{
		Context:     "aiops/sync-train",
		State:       "pending",
		Description: "Waiting for linked consumer compatibility PRs",
		TargetURL:   "https://ui.demo.test/repos/admin/go-gateway-svc/pipeline",
	}); err != nil {
		t.Fatalf("SetCommitStatus(aiops/sync-train) failed: %v", err)
	}
	if err := client.SetCommitStatus(ctx, "admin", "go-gateway-svc", "badsha2222", giteaadapter.CommitStatusInput{
		Context:     "aiops/timeout-budget",
		State:       "success",
		Description: "A(P)=4 <= 4 verified",
	}); err != nil {
		t.Fatalf("SetCommitStatus(aiops/timeout-budget) failed: %v", err)
	}
	checks, err := client.GetCommitChecks(ctx, "admin", "go-gateway-svc", "badsha2222")
	if err != nil || len(checks) != 2 || checks[0].Context != "aiops/sync-train" || checks[1].State != "success" {
		t.Fatalf("GetCommitChecks unexpected: %+v err=%v", checks, err)
	}

	// 8. Concurrent calls race test
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := client.DiscoverRepos(ctx); err != nil {
				t.Errorf("concurrent DiscoverRepos: %v", err)
			}
			if _, err := client.GetCommitChecks(ctx, "admin", "go-gateway-svc", "badsha2222"); err != nil {
				t.Errorf("concurrent GetCommitChecks: %v", err)
			}
		}()
	}
	wg.Wait()
	_ = io.Discard
}

func TestValidationAndReadOnlyForwarding(t *testing.T) {
	fake := newFakeGiteaServer()
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	// Missing BaseURL
	if _, err := giteaadapter.NewClient(giteaadapter.Config{}); !errors.Is(err, giteaadapter.ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for empty BaseURL, got %v", err)
	}
	if _, err := giteaadapter.NewCustomCAHTTPClientFromFile("", 0); !errors.Is(err, giteaadapter.ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for empty caCertPath, got %v", err)
	}

	c, err := giteaadapter.NewClient(giteaadapter.Config{
		BaseURL:          srv.URL,
		Token:            "tok",
		ServerVersion:    "1.22.3",
		SkipVersionCheck: true,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if c.BaseURL() != srv.URL || c.HTTPClient() == nil {
		t.Fatalf("unexpected client accessors: url=%q httpClient=%v", c.BaseURL(), c.HTTPClient())
	}

	ctx := context.Background()
	if _, err := c.CreateBlankRepo(ctx, giteaadapter.CreateBlankRepoOptions{Name: ""}); !errors.Is(err, giteaadapter.ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for empty repo name, got %v", err)
	}
	if _, err := c.CreateBlankRepo(ctx, giteaadapter.CreateBlankRepoOptions{Name: "x", Mode: "invalid"}); !errors.Is(err, giteaadapter.ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for invalid mode, got %v", err)
	}
	if _, err := c.MergePullRequest(ctx, "admin", "go-gateway-svc", 1, "fast-forward-bad", "", ""); !errors.Is(err, giteaadapter.ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for bad merge style, got %v", err)
	}
	if err := c.ReviewPullRequest(ctx, "admin", "go-gateway-svc", 1, "INVALID", ""); !errors.Is(err, giteaadapter.ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for bad review state, got %v", err)
	}
	if err := c.SetCommitStatus(ctx, "admin", "go-gateway-svc", "sha", giteaadapter.CommitStatusInput{Context: "ci", State: "bogus"}); !errors.Is(err, giteaadapter.ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for bad status state, got %v", err)
	}

	// OpenFixPR creating a brand-new label and deleting a file
	pr, err := c.OpenFixPR(ctx, giteaadapter.OpenFixPROptions{
		Owner:      "admin",
		Repo:       "go-gateway-svc",
		BaseBranch: "main",
		HeadBranch: "aiops/new-label-delete",
		Title:      "chore: delete obsolete file",
		Labels:     []string{"aiops-brand-new-label"},
		Files: []giteaadapter.FileChange{
			{Path: "extra-added.yaml", Delete: true},
		},
	})
	if err != nil || pr.Number <= 0 {
		t.Fatalf("OpenFixPR with new label + delete: pr=%+v err=%v", pr, err)
	}

	// Verify readOnlyClient forwards every RepoReader method cleanly.
	ro := giteaadapter.WrapReadOnly(c)
	if _, err := ro.GetFileContents(ctx, "admin", "go-gateway-svc", "main", "README.md"); err != nil {
		t.Fatalf("ro.GetFileContents: %v", err)
	}
	if _, err := ro.ListCommits(ctx, "admin", "go-gateway-svc", "main", 5); err != nil {
		t.Fatalf("ro.ListCommits: %v", err)
	}
	if _, err := ro.GetCommitDiff(ctx, "admin", "go-gateway-svc", "badsha2222"); err != nil {
		t.Fatalf("ro.GetCommitDiff: %v", err)
	}
	if _, err := ro.CompareCommits(ctx, "admin", "go-gateway-svc", "parent1111", "badsha2222"); err != nil {
		t.Fatalf("ro.CompareCommits: %v", err)
	}
	if _, err := ro.ListPullRequests(ctx, "admin", "go-gateway-svc", "all"); err != nil {
		t.Fatalf("ro.ListPullRequests: %v", err)
	}
	if _, err := ro.GetPullRequestDiff(ctx, "admin", "go-gateway-svc", pr.Number); err != nil {
		t.Fatalf("ro.GetPullRequestDiff: %v", err)
	}
	if _, err := ro.GetCommitChecks(ctx, "admin", "go-gateway-svc", "badsha2222"); err != nil {
		t.Fatalf("ro.GetCommitChecks: %v", err)
	}

	// Canceled context must fail immediately.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := ro.DiscoverRepos(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}
