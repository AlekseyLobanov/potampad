package webui

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"regexp"
	"slices"
	"strings"
)

// RuntimeReference identifies one complete, locally served runtime build.
type RuntimeReference struct {
	Language       string  `json:"language"`
	ProfileID      *string `json:"profile_id"`
	ManifestDigest string  `json:"manifest_digest"`
	ManifestURL    string  `json:"manifest_url"`
	DownloadBytes  int64   `json:"download_bytes"`
}
type RuntimeAsset struct {
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}
type RuntimeManifest struct {
	ProfileID      string                  `json:"profile_id"`
	PythonVersion  string                  `json:"python_version"`
	PyodideVersion string                  `json:"pyodide_version"`
	Assets         map[string]RuntimeAsset `json:"assets"`
	Packages       []RuntimePackage        `json:"packages"`
	Digest         string                  `json:"digest"`
}
type (
	runtimeEntry struct {
		complete  bool
		reference RuntimeReference
		raw       []byte
		manifest  RuntimeManifest
	}
	// RuntimeRegistry validates public generated manifests and their actual bytes.
	// Entries are immutable; current aliases select creation defaults while digest
	// entries retain prior Python builds without silently substituting versions.
	RuntimeRegistry struct {
		files      fs.FS
		entries    map[string]runtimeEntry
		current    map[string]string
		membership map[string][]string
	}
)

var (
	runtimeDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)
	wheelRuntime  = regexp.MustCompile(`^[a-f0-9]{64}/[A-Za-z0-9_.+-]+\.whl$`)
)

func DefaultRuntimeRegistry() *RuntimeRegistry {
	dist, err := fs.Sub(assets, assetDir)
	if err != nil {
		panic(err)
	}
	return NewRuntimeRegistry(dist)
}

func NewRuntimeRegistry(files fs.FS) *RuntimeRegistry {
	registry := &RuntimeRegistry{files: files, entries: map[string]runtimeEntry{}, current: map[string]string{}, membership: map[string][]string{}}
	names, _ := fs.Glob(files, "runtime/manifests/*.json")
	for _, name := range names {
		raw, err := fs.ReadFile(files, name)
		if err != nil {
			continue
		}
		entry, err := parseRuntime(raw)
		if err != nil || name != "runtime/manifests/"+entry.reference.ManifestDigest+".json" {
			continue
		}
		registry.entries[entry.reference.ManifestDigest] = entry
	}
	for _, profile := range []string{pythonBaseProfile, pythonNumpyProfile, pythonMLProfile} {
		raw, err := fs.ReadFile(files, "runtime/"+profile+".json")
		if err != nil {
			continue
		}
		entry, err := parseRuntime(raw)
		if err == nil && entry.manifest.ProfileID == profile {
			registry.entries[entry.reference.ManifestDigest] = entry
			registry.current[profile] = entry.reference.ManifestDigest
		}
	}
	raw, err := fs.ReadFile(files, "runtime/manifest.json")
	if err == nil {
		var index struct {
			Go json.RawMessage `json:"go"`
		}
		if json.Unmarshal(raw, &index) == nil {
			var goIndex struct {
				Assets json.RawMessage `json:"assets"`
				Digest string          `json:"digest"`
			}
			if json.Unmarshal(index.Go, &goIndex) == nil {
				body := []byte(`{"assets":` + string(goIndex.Assets) + `,"digest":"` + goIndex.Digest + `"}`)
				entry, err := parseRuntime(body)
				if err == nil {
					registry.entries[entry.reference.ManifestDigest] = entry
					registry.current["go"] = entry.reference.ManifestDigest
				}
			}
		}
	}
	registry.verifyEntries()
	return registry
}

func parseRuntime(raw []byte) (runtimeEntry, error) {
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return runtimeEntry{}, fmt.Errorf("compact runtime manifest: %w", err)
	}
	data := compact.Bytes()
	var manifest RuntimeManifest
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil {
		return runtimeEntry{}, fmt.Errorf("decode runtime manifest: %w", err)
	}
	suffix := []byte(`,"digest":"` + manifest.Digest + `"}`)
	if !runtimeDigest.MatchString(manifest.Digest) || !bytes.HasSuffix(data, suffix) {
		return runtimeEntry{}, errRuntimeManifest
	}
	body := append(bytes.Clone(data[:len(data)-len(suffix)]), '}')
	digest := sha256.Sum256(body)
	if hex.EncodeToString(digest[:]) != manifest.Digest {
		return runtimeEntry{}, errRuntimeManifest
	}
	language, profile, total, err := runtimeComposition(manifest)
	if err != nil {
		return runtimeEntry{}, err
	}
	return runtimeEntry{reference: RuntimeReference{Language: language, ProfileID: profile, ManifestDigest: manifest.Digest, ManifestURL: "/runtime/manifests/" + manifest.Digest + ".json", DownloadBytes: total}, raw: bytes.Clone(raw), manifest: manifest}, nil
}

func runtimeComposition(manifest RuntimeManifest) (string, *string, int64, error) {
	language := "go"
	var profile *string
	keys := []string{"loader", "wasm", "worker"}
	if manifest.ProfileID != "" {
		language = pythonRuntimeLanguage
		profile = &manifest.ProfileID
		keys = []string{"library", "loader", "lock", "module", "wasm", "worker"}
		if !slices.Contains([]string{pythonBaseProfile, pythonNumpyProfile, pythonMLProfile}, manifest.ProfileID) || manifest.PythonVersion != "3.14.2" || manifest.PyodideVersion != "314.0.8" {
			return "", nil, 0, errRuntimeManifest
		}
	}
	if !validRuntimePackages(manifest) || len(manifest.Assets) != len(keys) {
		return "", nil, 0, errRuntimeManifest
	}
	total, err := runtimeAssetBytes(manifest, keys, language)
	return language, profile, total, err
}

func runtimeAssetBytes(manifest RuntimeManifest, keys []string, language string) (int64, error) {
	seen := map[string]bool{}
	var total int64
	for _, key := range keys {
		asset, ok := manifest.Assets[key]
		if !ok || !validRuntimeAsset(asset, false) {
			return 0, errRuntimeManifest
		}
		if !seen[asset.File] {
			seen[asset.File] = true
			total += asset.Bytes
		}
	}
	for _, pkg := range manifest.Packages {
		if language != pythonRuntimeLanguage || !validRuntimeAsset(pkg.RuntimeAsset, true) || pkg.Name == "" || pkg.Version == "" {
			return 0, errRuntimeManifest
		}
		if !seen[pkg.File] {
			seen[pkg.File] = true
			total += pkg.Bytes
		}
	}
	counts := map[string]int{pythonBaseProfile: 0, pythonNumpyProfile: 1, pythonMLProfile: mlPackageCount}
	if language == pythonRuntimeLanguage && len(manifest.Packages) != counts[manifest.ProfileID] {
		return 0, errRuntimeManifest
	}
	return total, nil
}

func validRuntimeAsset(asset RuntimeAsset, wheel bool) bool {
	if !runtimeDigest.MatchString(asset.SHA256) || asset.Bytes < 0 || asset.Bytes > 1<<30 {
		return false
	}
	if wheel {
		return wheelRuntime.MatchString(asset.File) && strings.HasPrefix(asset.File, asset.SHA256+"/")
	}
	return versionedRuntime.MatchString("/runtime/"+asset.File) && strings.Contains(asset.File, "-"+asset.SHA256[:16])
}

func (r *RuntimeRegistry) available(entry runtimeEntry) bool {
	if !entry.complete {
		return false
	}
	check := func(asset RuntimeAsset) bool {
		info, err := fs.Stat(r.files, "runtime/"+asset.File)
		return err == nil && !info.IsDir() && info.Size() == asset.Bytes
	}
	for _, asset := range entry.manifest.Assets {
		if !check(asset) {
			return false
		}
	}
	for _, pkg := range entry.manifest.Packages {
		if !check(pkg.RuntimeAsset) {
			return false
		}
	}
	return true
}

func (r *RuntimeRegistry) verifyEntries() {
	verified := map[RuntimeAsset]bool{}
	checked := map[RuntimeAsset]bool{}
	verify := func(asset RuntimeAsset) bool {
		if checked[asset] {
			return verified[asset]
		}
		checked[asset] = true
		file, err := r.files.Open("runtime/" + asset.File)
		if err != nil {
			return false
		}
		defer func() { _ = file.Close() }()
		hash := sha256.New()
		n, err := io.Copy(hash, io.LimitReader(file, asset.Bytes+1))
		ok := err == nil && n == asset.Bytes && hex.EncodeToString(hash.Sum(nil)) == asset.SHA256
		verified[asset] = ok
		return ok
	}
	for digest, entry := range r.entries {
		complete := true
		for _, asset := range entry.manifest.Assets {
			complete = verify(asset) && complete
		}
		for _, pkg := range entry.manifest.Packages {
			complete = verify(pkg.RuntimeAsset) && complete
		}
		entry.complete = complete
		r.entries[digest] = entry
		if !complete {
			continue
		}
		for _, asset := range entry.manifest.Assets {
			path := "/runtime/" + asset.File
			r.membership[path] = append(r.membership[path], digest)
		}
		for _, pkg := range entry.manifest.Packages {
			path := "/runtime/" + pkg.File
			r.membership[path] = append(r.membership[path], digest)
		}
	}
}

func (r *RuntimeRegistry) Catalog() []RuntimeReference {
	items := []RuntimeReference{}
	for _, entry := range r.entries {
		if r.available(entry) {
			items = append(items, entry.reference)
		}
	}
	slices.SortFunc(items, func(a, b RuntimeReference) int {
		left, right := "", ""
		if a.ProfileID != nil {
			left = *a.ProfileID
		}
		if b.ProfileID != nil {
			right = *b.ProfileID
		}
		return strings.Compare(a.Language+left+a.ManifestDigest, b.Language+right+b.ManifestDigest)
	})
	return items
}

func (r *RuntimeRegistry) Current(key string) (RuntimeReference, []byte, bool) {
	return r.Lookup(r.current[key], true)
}

func (r *RuntimeRegistry) Lookup(digest string, available bool) (RuntimeReference, []byte, bool) {
	entry, ok := r.entries[digest]
	if !ok || (available && !r.available(entry)) {
		return RuntimeReference{}, nil, false
	}
	return entry.reference, bytes.Clone(entry.raw), true
}

func ParseRuntimeReference(raw []byte) (RuntimeReference, error) {
	entry, err := parseRuntime(raw)
	return entry.reference, err
}

func (r *RuntimeRegistry) KnownAsset(path string) bool {
	for _, digest := range r.membership[path] {
		if r.available(r.entries[digest]) {
			return true
		}
	}
	return false
}

const (
	pythonRuntimeLanguage = "python"
	pythonBaseProfile     = "python-base"
	pythonNumpyProfile    = "python-numpy"
	pythonMLProfile       = "python-ml"
	mlPackageCount        = 5
)

var errRuntimeManifest = errors.New("invalid runtime manifest")

func validRuntimePackages(manifest RuntimeManifest) bool {
	if manifest.ProfileID == "" {
		return manifest.PythonVersion == "" && manifest.PyodideVersion == "" && len(manifest.Packages) == 0
	}
	if manifest.Packages == nil {
		return false
	}
	approved := map[string]string{"numpy": "2.4.6", "scipy": "1.18.0", "scikit-learn": "1.8.0", "joblib": "1.5.3", "threadpoolctl": "3.6.0"}
	seen := map[string]bool{}
	for _, pkg := range manifest.Packages {
		if seen[pkg.Name] || approved[pkg.Name] != pkg.Version {
			return false
		}
		if manifest.ProfileID == pythonNumpyProfile && pkg.Name != "numpy" {
			return false
		}
		seen[pkg.Name] = true
	}
	return true
}

// RuntimePackage is one approved wheel and its original response identity.
type RuntimePackage struct {
	RuntimeAsset
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Configured returns a validated current descriptor even when its assets are missing.
func (r *RuntimeRegistry) Configured(key string) (RuntimeReference, []byte, bool) {
	return r.Lookup(r.current[key], false)
}
