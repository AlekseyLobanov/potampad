package webui

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func runtimeFixture(t *testing.T, profile string) (fstest.MapFS, string) {
	t.Helper()
	files := fstest.MapFS{}
	asset := func(label string) RuntimeAsset {
		body := []byte(label)
		digest := sha256.Sum256(body)
		hash := hex.EncodeToString(digest[:])
		extension := ".js"
		if label == "wasm" {
			extension = ".wasm"
		}
		name := label + "-" + hash[:16] + extension
		files["runtime/"+name] = &fstest.MapFile{Data: body}
		return RuntimeAsset{File: name, SHA256: hash, Bytes: int64(len(body))}
	}
	assets := map[string]RuntimeAsset{}
	for _, key := range []string{"library", "loader", "lock", "module", "wasm", "worker"} {
		assets[key] = asset(key)
	}
	packages := []map[string]any{}
	if profile == "python-numpy" {
		body := []byte("numpy")
		digest := sha256.Sum256(body)
		hash := hex.EncodeToString(digest[:])
		file := hash + "/numpy.whl"
		files["runtime/"+file] = &fstest.MapFile{Data: body}
		packages = append(packages, map[string]any{"name": "numpy", "version": "2.4.6", "file": file, "sha256": hash, "bytes": len(body)})
	}
	rawAssets, _ := json.Marshal(assets)
	rawPackages, err := json.Marshal(packages)
	if err != nil {
		t.Fatal(err)
	}
	body := `{"profile_id":"` + profile + `","python_version":"3.14.2","pyodide_version":"314.0.8","assets":` + string(rawAssets) + `,"packages":` + string(rawPackages) + `}`
	digest := sha256.Sum256([]byte(body))
	hash := hex.EncodeToString(digest[:])
	raw := body[:len(body)-1] + `,"digest":"` + hash + `"}` + "\n"
	files["runtime/"+profile+".json"] = &fstest.MapFile{Data: []byte(raw)}
	files["runtime/manifests/"+hash+".json"] = &fstest.MapFile{Data: []byte(raw)}
	return files, hash
}

func TestRuntimeRegistry(t *testing.T) {
	files, digest := runtimeFixture(t, "python-numpy")
	registry := NewRuntimeRegistry(files)
	if len(registry.Catalog()) != 1 {
		t.Fatal("complete profile absent")
	}
	reference, raw, ok := registry.Current("python-numpy")
	if !ok || reference.ManifestDigest != digest || reference.DownloadBytes <= 0 {
		t.Fatal("current descriptor")
	}
	if derived, err := ParseRuntimeReference(raw); err != nil || derived.ManifestDigest != digest {
		t.Fatalf("parse %v", err)
	}
	handler := checkRuntimeServing(t, files, digest)
	delete(files, "runtime/python-numpy.json")
	retained := NewRuntimeRegistry(files)
	if len(retained.Catalog()) != 1 {
		t.Fatal("retained runtime missing")
	}
	if _, _, ok := retained.Current("python-numpy"); ok {
		t.Fatal("retained incorrectly selected as current")
	}
	for path := range files {
		if strings.HasSuffix(path, ".whl") {
			delete(files, path)
		}
	}
	if len(registry.Catalog()) != 0 {
		t.Fatal("missing assets advertised")
	}
	if _, _, ok := registry.Lookup(digest, false); !ok {
		t.Fatal("descriptor lost")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/runtime/manifests/"+digest+".json", nil))
	if response.Code != http.StatusNotFound || strings.Contains(response.Header().Get("Cache-Control"), "immutable") {
		t.Fatal("missing runtime cached")
	}
	if _, err := ParseRuntimeReference([]byte(`{"digest":"bad"}`)); err == nil {
		t.Fatal("bad digest accepted")
	}
	files, digest = runtimeFixture(t, "python-base")
	file := files["runtime/manifests/"+digest+".json"]
	file.Data = []byte(strings.ReplaceAll(string(file.Data), "3.14.2", "3.14.3"))
	delete(files, "runtime/python-base.json")
	if len(NewRuntimeRegistry(files).Catalog()) != 0 {
		t.Fatal("corruption accepted")
	}
}

type countedRuntimeFS struct {
	fstest.MapFS
	reads int
}

func (files *countedRuntimeFS) Open(name string) (fs.File, error) {
	file, err := files.MapFS.Open(name)
	if err != nil {
		return nil, fmt.Errorf("open counted runtime: %w", err)
	}
	return &countedRuntimeFile{File: file, owner: files}, nil
}

type countedRuntimeFile struct {
	fs.File
	owner *countedRuntimeFS
}

func (file *countedRuntimeFile) Read(buffer []byte) (int, error) {
	n, err := file.File.Read(buffer)
	file.owner.reads += n
	if errors.Is(err, io.EOF) {
		return n, io.EOF
	}
	if err != nil {
		return n, fmt.Errorf("read counted runtime: %w", err)
	}
	return n, nil
}

func TestRuntimeRegistryHashesOnce(t *testing.T) {
	fixture, digest := runtimeFixture(t, "python-numpy")
	files := &countedRuntimeFS{MapFS: fixture}
	registry := NewRuntimeRegistry(files)
	before := files.reads
	for range 20 {
		if len(registry.Catalog()) != 1 {
			t.Fatal("catalog")
		}
		if _, _, ok := registry.Lookup(digest, true); !ok {
			t.Fatal("lookup")
		}
		for path := range fixture {
			if strings.HasSuffix(path, ".whl") && !registry.KnownAsset("/"+path) {
				t.Fatal("membership")
			}
		}
	}
	if files.reads != before {
		t.Fatalf("immutable runtime reread%d payload bytes after construction", files.reads-before)
	}
}

func checkRuntimeServing(t *testing.T, files fstest.MapFS, digest string) http.Handler {
	t.Helper()
	handler := serveAssets(files)
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(method, "/runtime/manifests/"+digest+".json", nil))
		if response.Code != http.StatusOK || !strings.Contains(response.Header().Get("Cache-Control"), "immutable") {
			t.Fatalf("immutable manifest %d %v", response.Code, response.Header())
		}
	}
	for path := range files {
		if strings.HasSuffix(path, ".whl") {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/"+path, nil))
			if response.Code != http.StatusOK || !strings.Contains(response.Header().Get("Cache-Control"), "immutable") {
				t.Fatal("wheel cache")
			}
		}
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/runtime/python-numpy.json", nil))
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("mutable alias cache")
	}
	return handler
}

func TestRuntimeRegistryRejectsComposition(t *testing.T) {
	files, digest := runtimeFixture(t, "python-numpy")
	original := string(files["runtime/python-numpy.json"].Data)
	for _, bad := range []string{strings.Replace(original, `"name":"numpy"`, `"name":"unapproved"`, 1), strings.Replace(original, `"version":"2.4.6"`, `"version":"0.0.0"`, 1)} {
		body, _, _ := strings.Cut(strings.TrimSpace(bad), `,"digest":`)
		body += "}"
		hash := sha256.Sum256([]byte(body))
		identity := hex.EncodeToString(hash[:])
		raw := []byte(body[:len(body)-1] + `,"digest":"` + identity + `"}`)
		delete(files, "runtime/manifests/"+digest+".json")
		files["runtime/python-numpy.json"] = &fstest.MapFile{Data: raw}
		if len(NewRuntimeRegistry(files).Catalog()) != 0 {
			t.Fatal("unsupported package composition advertised")
		}
	}
}

func TestRuntimeGoRegistry(t *testing.T) {
	files, _ := runtimeFixture(t, "python-base")
	assets := map[string]RuntimeAsset{}
	for _, key := range []string{"loader", "wasm", "worker"} {
		body := []byte("go-" + key)
		hash := sha256.Sum256(body)
		digest := hex.EncodeToString(hash[:])
		name := "go-" + key + "-" + digest[:16] + ".js"
		files["runtime/"+name] = &fstest.MapFile{Data: body}
		assets[key] = RuntimeAsset{File: name, SHA256: digest, Bytes: int64(len(body))}
	}
	encoded, _ := json.Marshal(assets)
	body := `{"assets":` + string(encoded) + `}`
	hash := sha256.Sum256([]byte(body))
	digest := hex.EncodeToString(hash[:])
	raw := []byte(body[:len(body)-1] + `,"digest":"` + digest + `"}`)
	files["runtime/manifest.json"] = &fstest.MapFile{Data: []byte(`{"go":` + string(raw) + `}`)}
	registry := NewRuntimeRegistry(files)
	reference, manifest, ok := registry.Current("go")
	if !ok || reference.Language != "go" || reference.ProfileID != nil || reference.ManifestDigest != digest || string(manifest) != string(raw) {
		t.Fatalf("Go descriptor %+v %v", reference, ok)
	}
	response := httptest.NewRecorder()
	serveAssets(files).ServeHTTP(response, httptest.NewRequest(http.MethodGet, reference.ManifestURL, nil))
	if response.Code != http.StatusOK || response.Body.String() != string(raw) {
		t.Fatal("Go manifest")
	}
	for name := range files {
		if strings.HasPrefix(name, "runtime/go-worker-") {
			files[name].Data[0] ^= 1
		}
	}
	if _, _, ok := NewRuntimeRegistry(files).Current("go"); ok {
		t.Fatal("corrupt Go runtime advertised")
	}
	if _, _, ok := NewRuntimeRegistry(files).Current("python-base"); !ok {
		t.Fatal("unrelated Python runtime suppressed")
	}
}

func TestRuntimeRejectsUnknownWheel(t *testing.T) {
	files, digest := runtimeFixture(t, "python-numpy")
	delete(files, "runtime/python-numpy.json")
	delete(files, "runtime/manifests/"+digest+".json")
	for path := range files {
		if strings.HasSuffix(path, ".whl") {
			response := httptest.NewRecorder()
			serveAssets(files).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/"+path, nil))
			if response.Code != http.StatusNotFound {
				t.Fatalf("unknown wheel served%d", response.Code)
			}
		}
	}
}

func TestRuntimeCorruptAssetAtConstruction(t *testing.T) {
	for _, retained := range []bool{false, true} {
		files, digest := runtimeFixture(t, "python-base")
		if retained {
			delete(files, "runtime/python-base.json")
		}
		for path := range files {
			if strings.HasSuffix(path, ".js") {
				files[path].Data[0] ^= 1
				break
			}
		}
		registry := NewRuntimeRegistry(files)
		if len(registry.Catalog()) != 0 {
			t.Fatal("same-length corrupt bytes advertised")
		}
		if _, _, ok := registry.Lookup(digest, true); ok {
			t.Fatal("corrupt retained/current runtime available")
		}
	}
}

func TestRuntimeRejectsUnregisteredCore(t *testing.T) {
	for _, scenario := range []string{"orphan", "missing manifest", "rejected manifest", "missing required asset", "corrupt required asset"} {
		t.Run(scenario, func(t *testing.T) {
			files, digest := runtimeFixture(t, "python-base")
			var manifest RuntimeManifest
			if err := json.Unmarshal(files["runtime/python-base.json"].Data, &manifest); err != nil {
				t.Fatal(err)
			}
			requested := "/runtime/" + manifest.Assets["worker"].File
			switch scenario {
			case "orphan":
				requested = "/runtime/orphan-0123456789abcdef.js"
				files = fstest.MapFS{"runtime/orphan-0123456789abcdef.js": {Data: []byte("unverified")}}
			case "missing manifest":
				delete(files, "runtime/python-base.json")
				delete(files, "runtime/manifests/"+digest+".json")
			case "rejected manifest":
				files["runtime/python-base.json"].Data = []byte("{}")
				files["runtime/manifests/"+digest+".json"].Data = []byte("{}")
			case "missing required asset":
				delete(files, "runtime/"+manifest.Assets["wasm"].File)
			case "corrupt required asset":
				files["runtime/"+manifest.Assets["wasm"].File].Data[0] ^= 1
			}
			response := httptest.NewRecorder()
			serveAssets(files).ServeHTTP(response, httptest.NewRequest(http.MethodGet, requested, nil))
			if response.Code != http.StatusNotFound || strings.Contains(response.Header().Get("Cache-Control"), "immutable") {
				t.Fatalf("unregistered core served%d %v", response.Code, response.Header())
			}
		})
	}
}

func TestRuntimePublicExceptions(t *testing.T) {
	files := fstest.MapFS{}
	for _, name := range []string{"manifest.json", "python-base.json", "python-numpy.json", "python-ml.json", "Pyodide-0123456789abcdef.txt", "CPython-0123456789abcdef.txt", "Emscripten-0123456789abcdef.txt", "LICENSE-0123456789abcdef", "licenses/python-profiles/index.json"} {
		files["runtime/"+name] = &fstest.MapFile{Data: []byte("{}")}
	}
	handler := serveAssets(files)
	for name := range files {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/"+name, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("public alias/license unavailable %s %d", name, response.Code)
		}
		if strings.HasSuffix(name, ".json") && response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("mutable public alias cached %s", name)
		}
	}
	files["runtime/orphan-0123456789abcdef.js"] = &fstest.MapFile{Data: []byte("unverified")}
	for _, path := range []string{"/runtime/licenses/../orphan-0123456789abcdef.js", "/runtime/./orphan-0123456789abcdef.js"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusNotFound {
			t.Fatalf("runtime namespace bypass %s %d", path, response.Code)
		}
	}
}
