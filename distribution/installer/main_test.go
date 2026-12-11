package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCacheAccess(t *testing.T) {
	cache := join(t.TempDir(), "模型 缓存")
	for i := 0; i < 2; i++ {
		if err := prepareCache(cache); err != nil {
			t.Fatal(err)
		}
	}
	for _, folder := range []string{cache, join(cache, "models", "SpireNet"), join(cache, "models", "AlphaDefect")} {
		left, err := filepath.Glob(join(folder, ".advisor-access-*"))
		if err != nil || len(left) != 0 {
			t.Fatalf("cache probes remain: %v, %v", left, err)
		}
	}
}

func TestCachePermissionConsent(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cache := join(root, "SpireCoach")
	if err := os.Mkdir(cache, 0700); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		account, err := user.Current()
		if err != nil {
			t.Fatal(err)
		}
		// As the owner we can change the ACL, but cannot create files until
		// the installer's scoped grant succeeds.
		out, err := exec.Command("icacls", cache, "/inheritance:r", "/grant:r", "*"+account.Uid+":(RX)").CombinedOutput()
		if err != nil {
			t.Fatalf("configure test ACL: %v: %s", err, out)
		}
		t.Cleanup(func() { exec.Command("icacls", cache, "/reset").Run() })
	} else {
		if os.Geteuid() == 0 {
			t.Skip("root bypasses owner permissions")
		}
		if err := os.Chmod(cache, 0500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(cache, 0700) })
	}
	previous := scanner
	t.Cleanup(func() { scanner = previous })
	scanner = bufio.NewScanner(strings.NewReader("\n"))
	if err := prepareCache(cache); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("declined grant: %v", err)
	}
	if err := checkCacheAccess(cache); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("permissions changed after cancellation: %v", err)
	}
	scanner = bufio.NewScanner(strings.NewReader("1\n"))
	if err := prepareCache(cache); err != nil {
		t.Fatalf("accepted grant: %v", err)
	}
}

// Exercise the macOS install layout without depending on a live Steam library.
func TestMacSteamLibrary(t *testing.T) {
	dir := t.TempDir()
	root, library := join(dir, "Steam"), join(dir, "外置硬盘 Steam 库")
	game := join(library, "steamapps", "common", "游戏测试")
	app := join(game, "SlayTheSpire2.app")
	bin := join(app, "Contents", "MacOS")
	write := func(path, value string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(value), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write(join(root, "steamapps", "libraryfolders.vdf"), "\"libraryfolders\"\n{\n\"1\"\n{\n\"path\" \""+filepath.ToSlash(library)+"\"\n}\n}")
	write(join(library, "steamapps", "appmanifest_2868840.acf"), "\"installdir\" \"游戏测试\"\n")
	write(join(bin, "SlayTheSpire2"), "")
	libs := libraries([]string{root})
	result := games(libs, "darwin")
	if len(result) != 1 || result[0] != bin || gameBin(app, "darwin") != bin {
		t.Fatalf("macOS 游戏目录定位错误：%v", result)
	}
	b := join(library, "steamapps", "workshop", "content", "2868840", "3737335127", base)
	write(join(b, "BaseLib.json"), "\ufeff"+`{"id":"BaseLib","version":"v3.4.8","dependencies":[{"id":"BaseLibCompatibilityHelper"}]}`)
	write(join(b, "BaseLib.dll"), "")
	write(join(b, "BaseLib.pck"), "")
	check := func(want bool) {
		t.Helper()
		found, err := findBase(join(bin, "mods"), libs, "v3.4.8")
		if err != nil || len(found) != 1 || found[0].usable != want {
			t.Fatalf("依赖检测错误：%v %v", found, err)
		}
	}
	check(false)
	write(join(b, "BaseLibCompatibilityHelper.json"), `{"id":"BaseLibCompatibilityHelper","version":"v0.0.0"}`)
	write(join(b, "BaseLibCompatibilityHelper.dll"), "")
	check(true)
}

func TestRetireOnlyOfficialFiles(t *testing.T) {
	dir := t.TempDir()
	dst := join(dir, "mods", advisor)
	if err := os.MkdirAll(join(dst, "models"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(join(dir, "resource", advisor), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(join(dir, "resource", advisor, advisor+".json"), []byte(`{"id":"AlphaDefectAdvisor"}`), 0644); err != nil {
		t.Fatal(err)
	}
	const rel = "models/test.pt"
	retiredFiles[rel] = []string{fmt.Sprintf("%x", sha256.Sum256([]byte("official")))}
	defer delete(retiredFiles, rel)
	for _, data := range []string{"official", "custom"} {
		if err := os.MkdirAll(join(dst, "models"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(join(dst, advisor+".json"), []byte(`{"id":"AlphaDefectAdvisor"}`), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(join(dst, rel), []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
		if err := updateMod(dir, join(dir, "resource"), advisor, files{advisor + ".json": fmt.Sprintf("%x", sha256.Sum256([]byte(`{"id":"AlphaDefectAdvisor"}`)))}, true, nil); err != nil {
			t.Fatal(err)
		}
		kept, err := os.ReadFile(join(dst, rel))
		if data == "official" && !os.IsNotExist(err) || data == "custom" && (err != nil || string(kept) != data) {
			t.Fatalf("%s: %s %v", data, kept, err)
		}
	}
}

func TestRuntimeUpgrade(t *testing.T) {
	for _, tc := range []struct {
		name, old                   string
		offline, bad, install, fail bool
		code                        int
	}{
		{"missing", "0.0.0.0", false, false, true, false, 0},
		{"old", "14.51.36247.00", false, false, true, false, 0},
		{"same", vcBaseline, false, false, false, false, 0},
		{"public Microsoft version", "14.52.37025.00", false, false, false, false, 0},
		{"newer", "14.52.37029.1", false, false, false, false, 0},
		{"offline usable", vcBaseline, true, false, false, false, 0},
		{"offline missing", "0.0.0.0", true, false, false, true, 0},
		{"invalid signature", "0.0.0.0", false, true, false, true, 0},
		{"cancelled", "0.0.0.0", false, false, true, true, 1602},
		{"restart", "0.0.0.0", false, false, true, false, 3010},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current, called, downloaded := tc.old, false, false
			err := updateVC(func(path string) (string, error) {
				if path == "" {
					return current, nil
				}
				if tc.bad {
					return "", errors.New("unsigned")
				}
				return vcBaseline, nil
			}, func(path string) error {
				downloaded = true
				if tc.offline {
					return errors.New("offline")
				}
				return nil
			},
				func(path string) (int, error) {
					called = true
					if tc.code == 0 {
						current = vcBaseline
					}
					return tc.code, nil
				})
			if downloaded == vcAtLeast(tc.old, vcBaseline) || called != tc.install || (err != nil) != tc.fail {
				t.Fatalf("download=%v install=%v err=%v", downloaded, called, err)
			}
		})
	}
}

func TestVCRejectOldDownload(t *testing.T) {
	err := updateVC(func(path string) (string, error) {
		if path == "" {
			return "0.0.0.0", nil
		}
		return "14.52.37024.0", nil
	}, func(string) error { return nil }, func(string) (int, error) {
		t.Fatal("installed an outdated download")
		return 0, nil
	})
	if err == nil || !strings.Contains(err.Error(), vcBaseline) {
		t.Fatalf("missing baseline diagnostic: %v", err)
	}
}

func TestVCDownloadRetry(t *testing.T) {
	for _, first := range []string{"unavailable", "truncated", "not found"} {
		t.Run(first, func(t *testing.T) {
			calls := 0
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if calls == 1 {
					switch first {
					case "unavailable":
						w.WriteHeader(http.StatusServiceUnavailable)
					case "truncated":
						w.Header().Set("Content-Length", "100")
						fmt.Fprint(w, "partial")
					default:
						w.WriteHeader(http.StatusNotFound)
					}
					return
				}
				fmt.Fprint(w, "complete")
			}))
			defer server.Close()
			path := join(t.TempDir(), "download.exe")
			err := downloadVCFrom(server.Client(), server.URL, path)
			if first == "not found" {
				if err == nil || calls != 1 {
					t.Fatalf("unexpected retry: %d, %v", calls, err)
				}
				return
			}
			got, readErr := os.ReadFile(path)
			if err != nil || calls != 2 || readErr != nil || string(got) != "complete" {
				t.Fatalf("calls=%d file=%q err=%v, %v", calls, got, err, readErr)
			}
		})
	}
}

// Exercise the exact installer download and signature checks without executing
// the redistributable or changing the machine's installed runtime.
func TestLiveMicrosoftDownload(t *testing.T) {
	if runtime.GOOS != "windows" || os.Getenv("ADVISOR_TEST_DOWNLOAD_VC") != "1" {
		t.Skip("optional live Microsoft download")
	}
	old, err := inspectVC("")
	if err != nil {
		t.Fatal(err)
	}
	path := join(t.TempDir(), "vc_redist.x64.exe")
	if err := downloadVC(path); err != nil {
		t.Fatal(err)
	}
	version, err := inspectVC(path)
	if err != nil || !vcAtLeast(version, vcBaseline) {
		t.Fatalf("Microsoft signature/version check: %q %v", version, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("installed %s, Microsoft signed download %s (%d bytes)", old, version, info.Size())
}

func TestInstalledMetadata(t *testing.T) {
	path := os.Getenv("ADVISOR_TEST_SIGNED_VC")
	if path == "" {
		t.Skip("optional real Windows metadata check")
	}
	old, err := inspectVC("")
	if err != nil {
		t.Fatal(err)
	}
	latest, err := inspectVC(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Log("installed", old, "signed candidate", latest)
	if !vcAtLeast(latest, vcBaseline) {
		t.Fatal(latest)
	}
}

func TestRequiredWeights(t *testing.T) {
	owned := files{modelDir + "SHA256SUMS": "present"}
	for _, line := range strings.Split(strings.TrimSpace(modelCatalog), "\n") {
		fields := strings.Fields(line)
		owned[modelDir+fields[1]] = fields[0]
	}
	beta, err := requiredWeights("0.115.0", owned)
	if err != nil || len(beta) != 6 {
		t.Fatalf("beta: %v %v", beta, err)
	}
	for _, w := range beta {
		if w.role == "愚者" {
			delete(owned, modelDir+w.name)
		}
	}
	if _, err := requiredWeights("0.115.0", owned); err == nil {
		t.Fatal("beta accepted missing Fool")
	}
	stable, err := requiredWeights("0.111.1", owned)
	if err != nil || len(stable) != 5 {
		t.Fatalf("stable: %v %v", stable, err)
	}
	owned[modelDir+stable[0].name] = "wrong"
	if _, err := requiredWeights("0.111.1", owned); err == nil {
		t.Fatal("accepted an altered package index")
	}
}

func TestWeightReadback(t *testing.T) {
	dir := t.TempDir()
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte("model")))
	expected := []weight{{"静默猎手", "SILENT-test.pt", hash}}
	row := hash + "  SILENT-test.pt\r\n"
	catalog := join(dir, modelDir, "SHA256SUMS")
	path := join(dir, modelDir, expected[0].name)
	put(t, catalog, row)
	if verifyWeights(dir, expected) == nil {
		t.Fatal("missing file accepted")
	}
	put(t, path, "model")
	if err := verifyWeights(dir, expected); err != nil {
		t.Fatal(err)
	}
	put(t, path, "xxxxx")
	if verifyWeights(dir, expected) == nil {
		t.Fatal("same-size corruption accepted")
	}
	put(t, path, "model")
	for _, bad := range []string{"", row + row, "wrong  SILENT-test.pt", row + "extra  other.pt"} {
		put(t, catalog, bad)
		if verifyWeights(dir, expected) == nil {
			t.Fatalf("accepted invalid catalog %q", bad)
		}
	}
}

func TestWeightFailureKeepsExistingAdvisor(t *testing.T) {
	game, resources := t.TempDir(), t.TempDir()
	old := join(game, "mods", advisor, advisor+".json")
	const original = `{"id":"AlphaDefectAdvisor","version":"3.0.0"}`
	put(t, old, original)
	owned := files{}
	for rel, content := range map[string]string{
		advisor + ".json":           `{"id":"AlphaDefectAdvisor","version":"3.0.1"}`,
		modelDir + "SHA256SUMS":     "wrong  SILENT-test.pt",
		modelDir + "SILENT-test.pt": "model",
	} {
		put(t, join(resources, advisor, rel), content)
		owned[rel] = fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
	}
	// Every streaming checksum passes. The independent catalog check must still
	// reject the staged installation before the old directory is renamed.
	expected := []weight{{"静默猎手", "SILENT-test.pt", owned[modelDir+"SILENT-test.pt"]}}
	err := updateMod(game, resources, advisor, owned, true, expected)
	if err == nil || !strings.Contains(err.Error(), "静默猎手") {
		t.Fatalf("expected role-specific failure, got %v", err)
	}
	if data, err := os.ReadFile(old); err != nil || string(data) != original {
		t.Fatal("existing installation changed")
	}
}

func TestRecoverTrustedIndexAndManifest(t *testing.T) {
	oldIndex, oldBackups := embeddedPackage, backups
	defer func() { embeddedPackage, backups = oldIndex, oldBackups }()
	dir := t.TempDir()
	rel := modelDir + "SHA256SUMS"
	const content = "original catalog"
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
	index := bundle{GameVersion: "0.115.0", Files: map[string]files{advisor: {rel: sum}}}
	raw, _ := json.Marshal(map[string]any{"Index": index, "Backups": map[string]string{advisor + "/" + rel: content}})
	embeddedPackage = string(raw)
	for _, bad := range []string{"", "{", `{"GameVersion":"wrong"}`} {
		if bad != "" {
			put(t, join(dir, "清单.json"), bad)
		}
		got, err := loadPackage(dir)
		if err != nil || got.GameVersion != index.GameVersion {
			t.Fatal("untrusted index", err)
		}
		dst := join(dir, "stage", rel)
		put(t, dst, "damaged")
		if err := restoreFile("", dst, advisor, rel, sum, nil, nil, errors.New("bad catalog")); err != nil {
			t.Fatal(err)
		}
		if actual, _ := fileHash(dst); actual != sum {
			t.Fatal("catalog not restored")
		}
	}
}

func TestUpdateDownloadsOnlyBadWeight(t *testing.T) {
	oldFetch, oldAllowed := fetchWeight, allowModelDownload
	defer func() { fetchWeight, allowModelDownload = oldFetch, oldAllowed }()
	game, resources := t.TempDir(), t.TempDir()
	root := join(game, "mods", advisor)
	manifest := advisor + ".json"
	old := `{"id":"AlphaDefectAdvisor","version":"3.0.0"}`
	put(t, join(root, manifest), old)
	owned := files{}
	catalog := ""
	var weights []weight
	for _, name := range []string{"IRONCLAD-test.pt", "SILENT-test.pt"} {
		hash := fmt.Sprintf("%x", sha256.Sum256([]byte(name)))
		owned[modelDir+name] = hash
		weights = append(weights, weight{name, name, hash})
		catalog += hash + "  " + name + "\n"
		put(t, join(root, modelDir, name), name)
	}
	put(t, join(root, modelDir, "SILENT-test.pt"), "damaged")
	for rel, data := range map[string]string{manifest: `{"id":"AlphaDefectAdvisor","version":"3.0.1"}`, modelDir + "SHA256SUMS": catalog} {
		put(t, join(resources, advisor, rel), data)
		owned[rel] = fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
	}
	allowModelDownload = true
	calls := 0
	fetchWeight = func(name, dst string) error {
		if name != "SILENT-test.pt" {
			t.Fatal("unexpected download", name)
		}
		calls++
		if calls == 1 {
			return errors.New("offline")
		}
		return os.WriteFile(dst, []byte(name), 0600)
	}
	if updateMod(game, resources, advisor, owned, true, weights) == nil || calls != 1 {
		t.Fatal("expected failed download")
	}
	if data, err := os.ReadFile(join(root, manifest)); err != nil || string(data) != old {
		t.Fatal("failed update changed the old installation")
	}
	if err := updateMod(game, resources, advisor, owned, true, weights); err != nil || calls != 2 {
		t.Fatal("selective recovery failed", err, calls)
	}
}

func TestRecoverModelSources(t *testing.T) {
	oldFetch, oldAllowed := fetchWeight, allowModelDownload
	defer func() { fetchWeight, allowModelDownload = oldFetch, oldAllowed }()
	dir := t.TempDir()
	const name = "SILENT-fixture.pt"
	rel := modelDir + name
	const good = "verified bytes"
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(good)))
	expected := []weight{{"静默猎手", name, hash}}
	dst := join(dir, "stage", rel)
	src := join(dir, "old", rel)
	downloads := 0
	content := good
	fetchWeight = func(n, p string) error {
		if n != name {
			t.Fatal(n)
		}
		downloads++
		return os.WriteFile(p, []byte(content), 0600)
	}
	repair := func() error {
		return restoreFile("", dst, advisor, rel, hash, []string{join(dir, "old")}, expected, errors.New("missing original"))
	}
	allowModelDownload = true
	put(t, src, good)
	if err := repair(); err != nil || downloads != 0 {
		t.Fatal("old copy not reused", err)
	}
	put(t, src, "damaged")
	cache := join(dir, "cache")
	t.Setenv("APPDATA", cache)
	t.Setenv("XDG_CONFIG_HOME", cache)
	cacheFile := join(modelCaches()[0], "models", "SpireNet", name)
	if strings.HasPrefix(cacheFile, dir+string(os.PathSeparator)) {
		put(t, cacheFile, good)
		if err := repair(); err != nil || downloads != 0 {
			t.Fatal("cache not reused", err)
		}
		put(t, cacheFile, "damaged")
	}
	oldSources := workshopSources
	defer func() { workshopSources = oldSources }()
	workshopSources = []string{join(dir, "workshop")}
	shared := join(workshopSources[0], rel)
	put(t, shared, good)
	if err := repair(); err != nil || downloads != 0 {
		t.Fatal("workshop copy not reused", err)
	}
	if got, err := fileHash(shared); err != nil || got != hash {
		t.Fatal("workshop copy changed", err)
	}
	put(t, shared, "damaged")
	if err := repair(); err != nil || downloads != 1 {
		t.Fatal("verified download", err)
	}
	content = "wrong download"
	err := repair()
	if err == nil || !strings.Contains(err.Error(), "missing original") || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatal("bad download or lost causes", err)
	}
	allowModelDownload = false
	if repair() == nil || downloads != 2 {
		t.Fatal("download without consent")
	}
}

// Point both variables at extracted 安装资源 directories from matching
// releases. Exercise a real upgrade without Steam discovery or system changes.
func TestPreviousPackageUpgrade(t *testing.T) {
	old, next := os.Getenv("ADVISOR_TEST_PREVIOUS_PACKAGE"), os.Getenv("ADVISOR_TEST_PACKAGE")
	if old == "" || next == "" {
		t.Skip("optional two-release upgrade test")
	}
	game := t.TempDir()
	dir := join(game, "mods", advisor)
	settings := join(dir, "settings.json")
	var previous bundle
	for i, resources := range []string{old, next} {
		var b bundle
		if err := readJSON(join(resources, "清单.json"), &b); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			previous = b
			if err := updateMod(game, resources, base, b.Files[base], true, nil); err != nil {
				t.Fatal(err)
			}
		} else {
			if previous.GameVersion != b.GameVersion || previous.Platform != b.Platform {
				t.Fatal("expected the same game branch and platform")
			}
			// A republished build can keep its version. In that case require a
			// different adapter so reinstalling the old files cannot pass.
			adapter := advisor + "-" + strings.TrimPrefix(b.GameVersion, "v") + ".bin"
			if !b.ReuseWeights && previous.Version == b.Version && previous.Files[advisor][adapter] == b.Files[advisor][adapter] {
				t.Fatal("expected a different adapter for a same-version upgrade")
			}
			put(t, settings, `{"keep":true}`)
			if b.ReuseWeights {
				// Even a reinstall of the same version must replace the adapter
				// and recover all weights from a renamed local installation.
				put(t, join(dir, adapter), "outdated")
				if err := os.Rename(dir, join(game, "mods", "renamed-advisor")); err != nil {
					t.Fatal(err)
				}
			}
		}
		weights, err := requiredWeights(b.GameVersion, b.Files[advisor])
		if err != nil {
			t.Fatal(err)
		}
		if err := updateMod(game, resources, advisor, b.Files[advisor], true, weights); err != nil {
			t.Fatal(err)
		}
		for id, files := range b.Files {
			for name, want := range files {
				if got, err := fileHash(join(game, "mods", id, name)); err != nil || got != want {
					t.Fatal(b.Version, id, name, err)
				}
			}
		}
	}
	if data, err := os.ReadFile(settings); err != nil || string(data) != `{"keep":true}` {
		t.Fatal("upgrade lost settings", err)
	}
}

func TestPackagedInstall(t *testing.T) {
	dir := os.Getenv("ADVISOR_TEST_PACKAGE")
	if dir == "" {
		t.Skip("optional full package integration test")
	}
	var index bundle
	if err := readJSON(join(dir, "清单.json"), &index); err != nil {
		t.Fatal(err)
	}
	if index.ReuseWeights {
		t.Skip("weightless package installation is covered by TestPreviousPackageUpgrade")
	}
	game := t.TempDir()
	// Exercise the upgrade path from the previously bundled dependency.
	oldAdvisor := join(game, "mods", "renamed-advisor")
	put(t, join(oldAdvisor, advisor+".json"), `{"id":"AlphaDefectAdvisor","version":"2.9.4"}`)
	put(t, join(oldAdvisor, advisor+".dll"), "old")
	old := join(game, "mods", base)
	if err := os.MkdirAll(old, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(join(old, "BaseLib.json"), []byte(`{"id":"BaseLib","version":"v3.4.8"}`), 0644); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{base, advisor} {
		var weights []weight
		if id == advisor {
			var err error
			weights, err = requiredWeights(index.GameVersion, index.Files[id])
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := updateMod(game, dir, id, index.Files[id], true, weights); err != nil {
			t.Fatal(err)
		}
	}
	if regular(join(oldAdvisor, advisor+".dll")) {
		t.Fatal("duplicate install remains")
	}
	for id, files := range index.Files {
		for path, want := range files {
			if got, e := fileHash(join(game, "mods", id, path)); e != nil || got != want {
				t.Fatal(path, e)
			}
		}
	}
	if version := readManifest(old, base).Version; version != index.BaseVersion || !versionOK(version, "3.4.9") {
		t.Fatalf("installed BaseLib %q, expected %q (at least 3.4.9)", version, index.BaseVersion)
	}
	if version := readManifest(join(game, "mods", advisor), advisor).Version; version != index.Version {
		t.Fatalf("installed advisor %q, expected %q", version, index.Version)
	}
}
func TestPlaneTail(t *testing.T) {
	dir := t.TempDir()
	src := join(dir, "input.pt")
	dst := join(dir, "restored.pt")
	if err := os.WriteFile(src+".planes", []byte("aebfcgd"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := installFile(src, dst); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(dst)
	if err != nil || string(b) != "abcdefg" {
		t.Fatal(string(b), err)
	}
}

func put(t *testing.T, path, value string) {
	t.Helper()
	if e := os.MkdirAll(filepath.Dir(path), 0755); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(path, []byte(value), 0644); e != nil {
		t.Fatal(e)
	}
}

func TestChecklistAndRemedies(t *testing.T) {
	previous := scanner
	defer func() { scanner = previous }()
	scanner = bufio.NewScanner(strings.NewReader("\n"))
	if bin, err := selectGame(nil); bin != "" || err != nil {
		t.Fatal("cancel must not raise an error")
	}
	old := attempts
	defer func() { attempts = old }()
	attempts = nil
	game := t.TempDir()
	res := join(game, "包", "安装资源")
	put(t, join(res, advisor, modelDir, "test.pt.planes"), "packed")
	inspectResources(game, res, bundle{Platform: "windows", GameVersion: "0.115.0"}, []weight{{"IRONCLAD", "test.pt", "unused"}, {"SILENT", "missing.pt", "unused"}}, true)
	log := strings.Join(attempts, "\n")
	for _, want := range []string{join(res, advisor, modelDir), join(game, "mods", advisor, modelDir), "[待还原校验] IRONCLAD  test.pt.planes", "[待恢复] SILENT", "worker.py", "runtime.pack"} {
		if !strings.Contains(log, want) {
			t.Fatalf("checklist missing %q", want)
		}
	}
	for _, err := range []error{os.ErrPermission, errors.New("游戏仍在运行"), errors.New("权重 自动恢复未完成"), errors.New("VC++"), errors.New("no space left on device")} {
		if remedy(err) == "" {
			t.Errorf("missing instructions for %v", err)
		}
	}
	if remedy(errors.New("unexpected internal error")) != "" {
		t.Error("unknown failures must ask for feedback")
	}
}

func TestFailureOutput(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"TMP", "TEMP", "TMPDIR"} {
		t.Setenv(key, dir)
	}
	for _, tc := range []struct {
		message, status string
		expanded        bool
	}{
		{"权重校验失败\nEND_TRACE", "[需要操作]", false},
		{"unknown\nEND_TRACE", "[需要反馈]", true},
	} {
		out, err := os.CreateTemp(dir, "stderr-")
		if err != nil {
			t.Fatal(err)
		}
		func() {
			old := os.Stderr
			defer func() { os.Stderr = old; out.Close() }()
			os.Stderr = out
			reportFailure(errors.New(tc.message))
		}()
		raw, err := os.ReadFile(out.Name())
		line := string(raw)
		if err != nil || !strings.Contains(line, tc.status) || strings.Contains(line, "END_TRACE") != tc.expanded {
			t.Fatalf("wrong console output %s", line)
		}
		_, file, ok := strings.Cut(line, "检测清单和完整错误已保存到 ")
		report, err := os.ReadFile(strings.TrimSpace(file))
		if !ok || err != nil || !strings.Contains(string(report), tc.message) || !strings.Contains(string(report), tc.status) {
			t.Fatalf("incomplete report %s", report)
		}
	}
}

func TestDetectNestedCopies(t *testing.T) {
	old := attempts
	defer func() { attempts = old }()
	game := t.TempDir()
	dst := join(game, "mods", advisor)
	res := join(game, "mods", "旧包", "安装资源")
	file := join(res, advisor, advisor+".json")
	const manifest = `{"id":"AlphaDefectAdvisor"}`
	put(t, join(dst, advisor+".json"), manifest)
	put(t, file+".install", manifest)
	if e := inspectLocations(game, res, nil); e != nil {
		t.Fatal(e)
	}
	if e := inspectLocations(game, join(dst, "安装资源"), nil); e == nil || remedy(e) == "" {
		t.Fatal("would replace installer source")
	}
	put(t, file, manifest)
	if e := inspectLocations(game, res, nil); e == nil || !strings.Contains(e.Error(), res) || remedy(e) == "" {
		t.Fatal("missed active nested copy")
	}
	if !regular(file) {
		t.Fatal("inspection modified the download")
	}
}

func TestBranchAndDuplicateUpgrade(t *testing.T) {
	game := t.TempDir()
	mods := join(game, "mods")
	dst, old := join(mods, advisor), join(mods, "旧版")
	other := join(mods, "SpireAdvisor")
	res := join(game, "资源")
	manifest := advisor + ".json"
	const id = `{"id":"AlphaDefectAdvisor"}`
	for _, dir := range []string{dst, old} {
		put(t, join(dir, manifest), id)
		put(t, join(dir, "runtime-osx-arm64.pack"), "obsolete")
		put(t, join(dir, advisor+"-0.114.0.bin"), "obsolete")
		put(t, join(dir, "settings.json"), "mine")
	}
	put(t, join(old, "models", "mine.pt"), "custom")
	put(t, join(old, "old.py"), "extra")
	put(t, join(other, manifest), `{"id":"SpireAdvisor"}`)
	put(t, join(res, advisor, manifest), id)
	owned := files{manifest: "bad"}
	if updateMod(game, res, advisor, owned, true, nil) == nil || !regular(join(old, manifest)) || !regular(join(dst, manifest)) {
		t.Fatal("bad payload changed existing installs")
	}
	owned[manifest] = fmt.Sprintf("%x", sha256.Sum256([]byte(id)))
	for _, install := range []bool{true, true, false} {
		if err := updateMod(game, res, advisor, owned, install, nil); err != nil {
			t.Fatal(err)
		}
		if regular(join(dst, manifest)) != install || regular(join(old, manifest)) || regular(join(dst, "runtime-osx-arm64.pack")) || regular(join(dst, advisor+"-0.114.0.bin")) || regular(join(dst, "old.py")) {
			t.Fatal("stale install or missing manifest")
		}
		for _, path := range []string{join(other, manifest), join(dst, "settings.json"), join(dst, "models", "mine.pt")} {
			if !regular(path) {
				t.Fatal("lost", path)
			}
		}
	}
	archived, err := filepath.Glob(join(game, ".advisor-install-*-preserved", "旧版", "old.py"))
	if err != nil || len(archived) != 1 {
		t.Fatal("missing archived file")
	}
}

func TestGameBranch(t *testing.T) {
	for _, mac := range []bool{false, true} {
		bin := t.TempDir()
		info := bin
		if mac {
			info = join(bin, "Contents", "Resources")
			bin = join(bin, "Contents", "MacOS")
		}
		for _, got := range []string{"0.111.1", "0.114.0", "0.115.0"} {
			put(t, join(info, "release_info.json"), fmt.Sprintf(`{"version":"v%s"}`, got))
			for _, want := range []string{"0.111.1", "0.115.0"} {
				if (checkGame(bin, want) == nil) != (got == want) {
					t.Fatalf("installed %s, package %s", got, want)
				}
			}
		}
	}
}
