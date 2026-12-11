package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const advisor = "AlphaDefectAdvisor"
const base = "BaseLib"
const workshop = "https://steamcommunity.com/sharedfiles/filedetails/?id=3737335127"

type manifest struct{ ID, Version string }
type files map[string]string
type bundle struct {
	Version, BaseVersion, Platform, GameVersion string
	Files                                       map[string]files
	ReuseWeights                                bool `json:",omitempty"`
}

var join = filepath.Join
var scanner = bufio.NewScanner(os.Stdin)

// Populated separately for each platform and game branch by build_installer.py.
var embeddedPackage string
var backups map[string]string
var attempts []string
var currentStep = "读取安装资源"
var allowModelDownload bool

// Read-only sources. Never include Workshop directories in local migration.
var workshopSources []string

func note(s string) {
	attempts = append(attempts, s)
	fmt.Println(s)
}

func check(status, item, detail string) {
	note(fmt.Sprintf("[%s] %s  %s", status, item, detail))
}

func under(path, root string) bool {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	relative, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(relative)
}

// Only inspect the selected game. Never close another process or touch its saves.
func gameRunning(bin string) (bool, error) {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command(join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe"), "-NoProfile", "-NonInteractive", "-Command",
			`[Console]::OutputEncoding=[Text.UTF8Encoding]::new($false); Get-Process -Name SlayTheSpire2 -ErrorAction SilentlyContinue | ForEach-Object { $_.Path }; exit 0`)
	} else {
		cmd = exec.Command("/bin/ps", "-axo", "comm=")
	}
	out, err := cmd.Output()
	if err != nil {
		return false, err
	}
	for _, line := range strings.Split(string(out), "\n") {
		exe := strings.TrimSpace(line)
		if filepath.IsAbs(exe) && strings.EqualFold(filepath.Dir(exe), filepath.Clean(bin)) &&
			(runtime.GOOS == "darwin" || strings.EqualFold(filepath.Base(exe), "SlayTheSpire2.exe")) {
			return true, nil
		}
	}
	return false, nil
}

func inspectLocations(bin, resources string, libs []string) error {
	mods := join(bin, "mods")
	dst := join(mods, advisor)
	check("目标", "模组目录", dst)
	if under(resources, dst) {
		return errors.New("安装资源位于将被替换的 Advisor 目录中，请先把整个安装包移到 mods 外")
	}
	if under(resources, mods) {
		check("注意", "解压位置", "建议将整个安装包移到 mods 外，避免与已安装的模组混淆")
	}
	entries, err := os.ReadDir(mods)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	found := 0
	var nested []string
	for _, d := range entries {
		dir := join(mods, d.Name())
		if !d.IsDir() {
			continue
		}
		if readManifest(dir, advisor).ID == advisor {
			if under(resources, dir) {
				return fmt.Errorf("安装包位于待更新的旧副本 %s 中，请先移到 mods 外", dir)
			}
			check("待更新", "本地 Advisor", dir)
			found++
		}
		for _, res := range []string{dir, join(dir, "安装资源")} {
			if readManifest(join(res, advisor), advisor).ID == advisor {
				check("需处理", "旧安装资源可能被游戏加载", "启动前移到 mods 外："+res)
				nested = append(nested, res)
			}
		}
	}
	if found == 0 {
		check("通过", "本地 Advisor", "未发现待替换的顶层副本")
	}
	workshopSources = nil
	for _, lib := range libs {
		root := join(lib, "steamapps", "workshop", "content", "2868840")
		items, e := os.ReadDir(root)
		if e != nil && !os.IsNotExist(e) {
			check("未核实", "工坊目录", e.Error())
			continue
		}
		for _, item := range items {
			dir := join(root, item.Name())
			for _, p := range []string{dir, join(dir, advisor)} {
				if readManifest(p, advisor).ID == advisor {
					workshopSources = append(workshopSources, p)
					check("注意", "检测到工坊文件", "使用本地版时请勿重复启用："+p)
				}
			}
		}
	}
	if len(nested) > 0 {
		return fmt.Errorf("发现带有效模组清单的嵌套副本，请将列出的旧解压包移到 mods 外：%s", strings.Join(nested, "，"))
	}
	return nil
}

func inspectResources(bin, resources string, b bundle, weights []weight, offline bool) {
	src := join(resources, advisor)
	dst := join(bin, "mods", advisor, modelDir)
	if b.ReuseWeights {
		check("更新包", "模型权重", "复用本机文件，逐个角色核对 SHA-256")
	} else {
		check("位置", "随包模型", join(src, modelDir))
	}
	check("位置", "安装后读取", dst)
	caches := modelCaches()
	if !offline {
		for _, cache := range caches {
			check("备用来源", "模型缓存", join(cache, "models", "SpireNet"))
		}
	}
	pack := "runtime"
	if b.Platform == "darwin" {
		pack = "runtime-osx-arm64"
	}
	adapterExt := ".dll"
	if b.GameVersion == "0.111.1" {
		adapterExt = ".bin"
	}
	for _, rel := range []string{advisor + ".dll", advisor + "-" + b.GameVersion + adapterExt, "worker.py", pack + ".pack", pack + ".sha256", modelDir + "SHA256SUMS"} {
		path := join(src, rel)
		status := "存在"
		if !regular(path) {
			status = "待恢复"
		} else if rel == modelDir+"SHA256SUMS" {
			if got, e := fileHash(path); e != nil || got != b.Files[advisor][rel] {
				status = "待恢复"
			} else {
				status = "通过"
			}
		}
		check(status, "安装资源", path)
	}
	for _, w := range weights {
		file := join(src, modelDir, w.name)
		if !regular(file) && !b.ReuseWeights {
			file += ".planes"
		}
		status := "待还原校验"
		if !regular(file) {
			status = "待恢复"
			if b.ReuseWeights {
				status = "待核验本机副本"
			}
		}
		check(status, w.role, filepath.Base(file))
		if offline {
			continue
		}
		paths := []string{join(dst, w.name)}
		for _, cache := range caches {
			paths = append(paths, join(cache, "models", "SpireNet", w.name))
		}
		for _, path := range distinct(paths) {
			if _, e := os.Stat(path); os.IsNotExist(e) {
				continue
			}
			got, e := fileHash(path)
			if e == nil && got == w.hash {
				check("通过", "已有副本", path)
			} else {
				check("不可复用", "已有副本", path)
				if e != nil {
					attempts = append(attempts, e.Error())
				}
			}
		}
	}
}

func loadPackage(resources string) (bundle, error) {
	var disk bundle
	err := readJSON(join(resources, "清单.json"), &disk)
	if embeddedPackage == "" {
		return bundle{}, errors.New("此安装器没有内置清单，请使用对应版本完整安装包中的安装器")
	}
	var trusted struct {
		Index   bundle
		Backups map[string]string
	}
	if e := json.Unmarshal([]byte(embeddedPackage), &trusted); e != nil {
		return bundle{}, fmt.Errorf("安装器内置清单无法读取：%w", e)
	}
	backups = trusted.Backups
	if err != nil || !reflect.DeepEqual(disk, trusted.Index) {
		if err != nil {
			attempts = append(attempts, err.Error())
		}
		check("已修复", "安装清单", "外部清单缺失或不匹配，已改用本安装器内置的清单。")
	} else {
		check("通过", "安装清单", join(resources, "清单.json"))
	}
	return trusted.Index, nil
}

func ask(prompt string) string {
	fmt.Print(prompt)
	if !scanner.Scan() {
		return ""
	}
	return strings.TrimSpace(scanner.Text())
}
func regular(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
func readJSON(path string, out any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf}), out)
}
func distinct(paths []string) []string {
	seen := map[string]bool{}
	var result []string
	for _, p := range paths {
		if p == "" || !filepath.IsAbs(p) {
			continue
		}
		p = filepath.Clean(p)
		key := p
		if runtime.GOOS == "windows" {
			key = strings.ToLower(p)
		}
		if !seen[key] {
			seen[key] = true
			result = append(result, p)
		}
	}
	return result
}
func steamRoots() []string {
	roots := []string{os.Getenv("SteamPath")}
	if runtime.GOOS == "windows" {
		// Output registry strings as UTF-8 even on non-English Windows.
		script := "[Console]::OutputEncoding=[Text.UTF8Encoding]::new($false); (Get-ItemProperty 'HKCU:\\Software\\Valve\\Steam' -ErrorAction SilentlyContinue).SteamPath; (Get-ItemProperty 'HKLM:\\SOFTWARE\\WOW6432Node\\Valve\\Steam' -ErrorAction SilentlyContinue).InstallPath"
		out, _ := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script).Output()
		for _, s := range strings.Split(string(out), "\n") {
			roots = append(roots, strings.TrimSpace(s))
		}
		roots = append(roots, join(os.Getenv("ProgramFiles(x86)"), "Steam"), join(os.Getenv("ProgramFiles"), "Steam"))
	} else {
		home, _ := os.UserHomeDir()
		roots = append(roots, join(home, "Library", "Application Support", "Steam"))
	}
	return distinct(roots)
}

var libraryField = regexp.MustCompile(`(?mi)^\s*"(?:path|[0-9]+)"\s+"([^"]+)"`)
var installField = regexp.MustCompile(`(?mi)^\s*"installdir"\s+"([^"]+)"`)

func libraries(roots []string) []string {
	paths := append([]string{}, roots...)
	for _, root := range roots {
		data, _ := os.ReadFile(join(root, "steamapps", "libraryfolders.vdf"))
		for _, m := range libraryField.FindAllSubmatch(data, -1) {
			paths = append(paths, strings.ReplaceAll(string(m[1]), `\\`, `\`))
		}
	}
	return distinct(paths)
}
func gameBin(path, platform string) string {
	if platform == "windows" {
		if regular(join(path, "SlayTheSpire2.exe")) {
			return path
		}
	} else {
		for _, p := range []string{join(path, "SlayTheSpire2.app", "Contents", "MacOS"), join(path, "Contents", "MacOS"), path} {
			if filepath.Base(p) != "MacOS" || !strings.EqualFold(filepath.Base(filepath.Dir(filepath.Dir(p))), "SlayTheSpire2.app") {
				continue
			}
			if regular(join(p, "SlayTheSpire2")) {
				return p
			}
			if runtime.GOOS == "darwin" {
				out, err := exec.Command("/usr/libexec/PlistBuddy", "-c", "Print :CFBundleExecutable", join(filepath.Dir(p), "Info.plist")).Output()
				name := strings.TrimSpace(string(out))
				if err == nil && name != "" && filepath.Base(name) == name && regular(join(p, name)) {
					return p
				}
			}
		}
	}
	return ""
}
func games(libs []string, platform string) []string {
	var result []string
	for _, lib := range libs {
		apps := join(lib, "steamapps")
		acf, _ := os.ReadFile(join(apps, "appmanifest_2868840.acf"))
		name := "Slay the Spire 2"
		if match := installField.FindSubmatch(acf); match != nil && filepath.IsLocal(string(match[1])) {
			name = string(match[1])
		}
		result = append(result, gameBin(join(apps, "common", name), platform))
	}
	return distinct(result)
}
func selectGame(libs []string) (string, error) {
	found := games(libs, runtime.GOOS)
	if len(found) == 1 {
		return found[0], nil
	}
	if len(found) > 1 {
		for i, p := range found {
			fmt.Printf("%d. %s\n", i+1, p)
		}
		input := ask("选择游戏编号，回车取消：")
		if input == "" {
			return "", nil
		}
		n, _ := strconv.Atoi(input)
		if n > 0 && n <= len(found) {
			return found[n-1], nil
		}
		return "", errors.New("选项无效，请输入列表中的游戏编号")
	}
	p := strings.Trim(ask("自动检测未找到游戏。请粘贴 Steam「浏览本地文件」打开的目录，回车退出："), "\"")
	if p == "" {
		return "", nil
	}
	if filepath.IsAbs(p) {
		if bin := gameBin(filepath.Clean(p), runtime.GOOS); bin != "" {
			return bin, nil
		}
	}
	return "", errors.New("未选中有效的游戏目录")
}

func readManifest(dir, id string) manifest {
	var m manifest
	if readJSON(join(dir, id+".json"), &m) != nil || m.ID != id {
		return manifest{}
	}
	return m
}
func versionOK(version, min string) bool {
	parse := func(s string) ([3]int, bool) {
		var n [3]int
		parts := strings.Split(strings.TrimPrefix(s, "v"), ".")
		if len(parts) != 3 {
			return n, false
		}
		for i, p := range parts {
			v, err := strconv.Atoi(p)
			if err != nil || v < 0 {
				return n, false
			}
			n[i] = v
		}
		return n, true
	}
	a, ok := parse(version)
	b, valid := parse(min)
	if !ok || !valid {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return true
}

type dependency struct {
	path, version string
	usable        bool
}

func findBase(mods string, libs []string, min string) ([]dependency, error) {
	roots := []string{mods}
	for _, p := range libs {
		roots = append(roots, join(p, "steamapps", "workshop", "content", "2868840", "3737335127"))
	}
	var list []dependency
	for _, root := range distinct(roots) {
		if _, err := os.Stat(root); os.IsNotExist(err) {
			continue
		}
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !strings.EqualFold(d.Name(), "BaseLib.json") {
				return nil
			}
			p := filepath.Dir(path)
			m := readManifest(p, base)
			helper := "BaseLibCompatibilityHelper"
			good := versionOK(m.Version, min) && regular(join(p, "BaseLib.dll")) && regular(join(p, "BaseLib.pck"))
			var spec struct{ Dependencies []manifest }
			if err := readJSON(path, &spec); err != nil {
				good = false
			}
			for _, dep := range spec.Dependencies {
				if dep.ID == helper {
					good = good && readManifest(p, helper).ID == helper && regular(join(p, helper+".dll"))
				}
			}
			list = append(list, dependency{p, m.Version, good})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return list, nil
}

// Keep user-added files when replacing a known mod. Work outside mods so the
// game's recursive manifest discovery never sees an old or half-copied mod.
func copyFile(src, dst string) (string, error) {
	return writeVerifiedCopy(src, dst, func(out io.Writer, in io.Reader) error {
		_, err := io.Copy(out, in)
		return err
	})
}

// Both plain files and byte-grouped checkpoints are hashed as installed.
func writeVerifiedCopy(src, dst string, copyData func(io.Writer, io.Reader) error) (string, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	if err = os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return "", err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	err = copyData(io.MultiWriter(out, hash), in)
	closeErr := out.Close()
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), closeErr
}

func installFile(src, dst string) (string, error) {
	if strings.HasSuffix(src, ".json") && regular(src+".install") {
		return copyFile(src+".install", dst)
	}
	if strings.HasSuffix(src, ".pt") && !regular(src) && regular(src+".planes") {
		return writeVerifiedCopy(src+".planes", dst, restorePlanes)
	}
	return copyFile(src, dst)
}

var fetchWeight = func(name, dst string) error {
	client := http.Client{Timeout: 4 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" || len(via) >= 10 {
			return errors.New("模型下载重定向异常")
		}
		return nil
	}}
	res, err := client.Get("https://github.com/YuuLuo/spirenet/releases/download/v2.2/" + name)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub %s", res.Status)
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(res.Body, (128<<20)+1))
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if n > 128<<20 {
		return errors.New("下载的模型超过大小限制")
	}
	return closeErr
}

func modelCaches() []string {
	var dirs []string
	if p, err := os.UserConfigDir(); err == nil {
		dirs = append(dirs, join(p, "SlayTheSpire2", "SpireCoach"))
	}
	if p, err := os.UserCacheDir(); err == nil {
		dirs = append(dirs, join(p, "SpireCoach", "runtime"))
	}
	if runtime.GOOS == "darwin" {
		if home, err := os.UserHomeDir(); err == nil {
			dirs = append(dirs, join(home, "Library", "Application Support", "SpireCoach", "runtime"), join(home, ".local", "share", "SpireCoach", "runtime"))
		}
	}
	return dirs
}

// Only write inside the fresh staging directory. Never repair in place or take
// a similarly named model from another role. Every source must match the hash.
func restoreFile(src, dst, id, rel, want string, roots []string, weights []weight, initial error) error {
	var role string
	for _, w := range weights {
		if rel == modelDir+w.name && want == w.hash {
			role = w.role
			break
		}
	}
	label := rel
	if role != "" {
		label = role + "权重 " + rel
	}
	reuse := role != "" && os.IsNotExist(initial)
	if reuse {
		note("正在查找并核验本机的" + role + "权重。")
	} else {
		note(label + " 校验未通过，正在自动修复。")
	}
	failures := []error{initial}
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return errors.Join(initial, err)
	}
	try := func(source string, write func() error) bool {
		if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
			failures = append(failures, err)
			return false
		}
		err := write()
		if err == nil {
			var got string
			got, err = fileHash(dst)
			if err == nil && got != want {
				err = fmt.Errorf("SHA-256 不符，预期 %s，实际 %s", want, got)
			}
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("%s：%w", source, err))
			return false
		}
		status := "已修复"
		if reuse {
			status = "通过"
		}
		check(status, label, source+"，SHA-256 校验通过")
		return true
	}
	if data, ok := backups[id+"/"+rel]; ok && try("内置备份", func() error { return os.WriteFile(dst, []byte(data), 0644) }) {
		return nil
	}
	if role != "" && regular(src) && regular(src+".planes") && try("随包分组文件", func() error {
		_, e := writeVerifiedCopy(src+".planes", dst, restorePlanes)
		return e
	}) {
		return nil
	}
	var candidates []string
	for _, root := range roots {
		candidates = append(candidates, join(root, rel))
	}
	if role != "" {
		for _, cache := range modelCaches() {
			candidates = append(candidates, join(cache, "models", "SpireNet", filepath.Base(rel)))
		}
		for _, root := range workshopSources {
			candidates = append(candidates, join(root, rel))
		}
	}
	for _, candidate := range distinct(candidates) {
		if regular(candidate) && try("本机副本 "+candidate, func() error { _, e := copyFile(candidate, dst); return e }) {
			return nil
		}
	}
	if role != "" && allowModelDownload {
		note("本机没有可用的" + role + "副本，正在从 SpireNet 官方 GitHub 补下该角色权重……")
		if try("GitHub 下载", func() error { return fetchWeight(filepath.Base(rel), dst) }) {
			return nil
		}
	}
	return fmt.Errorf("%s 自动恢复未完成：%w", label, errors.Join(failures...))
}

// Reverse the installer-only grouping, including a final partial block.
func restorePlanes(out io.Writer, in io.Reader) error {
	buf, raw := make([]byte, 1<<20), make([]byte, 1<<20)
	for {
		n, err := io.ReadFull(in, buf)
		if err == io.EOF {
			return nil
		}
		if err != nil && err != io.ErrUnexpectedEOF {
			return err
		}
		j := 0
		for lane := 0; lane < 4; lane++ {
			for i := lane; i < n; i += 4 {
				raw[i] = buf[j]
				j++
			}
		}
		if _, err := out.Write(raw[:n]); err != nil {
			return err
		}
		if err == io.ErrUnexpectedEOF {
			return nil
		}
	}
}

// Only exact, previously shipped files may be left behind during migration.
// A custom checkpoint at the same path must survive the upgrade.
var retiredFiles = map[string][]string{
	"spirenet/fair-localization-eng.json": {"dae3f5c34f045ef580fe2ae7731383d3eae8831fa8363829cca35f47e63373b2"},
	"spirenet/models/FOOL-s44fr4-h15-v255133-ema.pt": {"579f2cad5bc2076ba39a35d7050fe924ad33d67e2e74370f56037322ac9d52c0"},
	"spirenet/catalog_features.npz":                  {"a1dda63b90bbb7af4865f024142a1a6aeba5581313f99cffecf0f88f7d24d777"},
	"spirenet/models/DEFECT-S48-v31332-ema.pt":       {"2d01ed05a3e529097b34e0dc906e9ce9b97beb3f5f1f783fbfcf468b24be774f"},
	"spirenet/models/FOOL-S44f-v186154-ema.pt":       {"c699cea2f6c8295ec1e2ce4eda685dfe451401ed8de6cf99e8e34c941f04a380"},
	"spirenet/models/IRONCLAD-S49-v41954-ema.pt":     {"7834cb9f99c75aaee9eb7b919f4fcf1b2ed443b529907e9d014df23ee33fc686"},
	"spirenet/models/NECROBINDER-S50-v43692-ema.pt":  {"6bc382f55902d4c4441d21909ce89d819ee787d1d82b4f337d38f704f41ab0f1"},
	"spirenet/models/REGENT-S58-v8515-ema.pt":        {"9df4b0e869a022458eb61ce163fbf0227a0f36a7cff7135e5fb6c4188a4841f2"},
	"spirenet/models/SILENT-S35v3-v133333-ema.pt":    {"b3b7951fce2e4c98fad5dbe3165e62cd116ed1bb883838f62853fc3ed594c3dc"},
	"spirenet/spire/_native.cp312-win_amd64.pyd":     {"90250b409f801802dde937744892410f22f51f210f66b2dbdf863afe421c100a"},
	"models/fool_ema_v24181.pt":                      {"6ea4fdc5fbb49cb61558f45269a3b2194b54b9dce5969662bc64745a0e99241d", "03ee53364388993203b6ce6764ef957df804a2b53820cd6a8098aee0cad66234"},
	"models/ironclad_ema_v24782.pt":                  {"78ba58312335b1a49823fdaf6aa263ee46f9dae46b5d4753bc609eb671588f20", "435f2049da297e10aa156f6021079559e24c5ed9c48aae754a448c4fa1f8452f"},
	"models/necrobinder_raw_v25875.pt":               {"587be7c75b4b19ecc2c8694894e12dc122d5db0da0a0738f94a07749a9d8d674", "af1e07aa05dfff0ec296b444094948b514de64f82f356aaa3d7a8daa1cebaebc"},
	"models/regent_student_e8.pt":                    {"744256ed7049691f0e25c61d58f892d244cecc92ad34ec864c81dd21776c478d", "95af3683613cc7c1d151ab5a91e635f578e33d52a43ad66bd2b81e5636b0b408"},
	"models/silent_ema_v26428.pt":                    {"800b8cc293d834661c890deb72fc7940ed85766e767e58a84cdd5495b6d85d82", "8b0eb274723ee932b02c12f6a71021021bf2108b3eb6af1c7e3f534cb64916f2"},
	"models/student_e_v165018.pt":                    {"f51545673c578e0d2970a3cf1fd5cb47fd894bc4bbbdcfe962c2b472828ac44e", "6a6a6681629b3f1195630d7da069f465927c63e4abac4fe35bca75350e7b5479"},
	"spirenet/models/defect-19m-ema.pt":              {"8397ef85d7c9ef1bd469f3c98471b67d5dea43c7afbc408943d4ae5d13dad277"},
	"spirenet/models/fool-19m-ema.pt":                {"98fb3339937a53371a374d9a961b4dd58ec5e1c15e518d38d9bb44929d4bcfe7"},
	"spirenet/models/ironclad-4m-ema.pt":             {"843acad778268cac5f5c5afe5c0c412d9ae7fd4c30ac6397b58d4082a114fc17"},
	"spirenet/models/silent-19m-ema.pt":              {"caba22ade6d20ec966436d5492ed3d6ebca47a9d70695536f3084df2e0bb5159"},
}

func checkGame(bin, want string) error {
	dirs := []string{bin}
	if filepath.Base(bin) == "MacOS" {
		dirs = append(dirs, join(bin, "..", "Resources"), join(bin, "..", "..", ".."))
	}
	for _, dir := range dirs {
		var info struct{ Version string }
		if readJSON(join(dir, "release_info.json"), &info) != nil {
			continue
		}
		got := strings.TrimLeft(strings.TrimSpace(info.Version), "vV")
		if (got == "0.111.1" || got == "0.114.0" || got == "0.115.0") && got != want {
			return fmt.Errorf("游戏是 v%s，此包适用于 v%s。请下载对应版本的安装包", got, want)
		}
		if got == want {
			check("通过", "游戏版本", "v"+got+"  "+join(dir, "release_info.json"))
			return nil
		}
		if got != "" {
			check("未核实", "游戏版本", "检测到 v"+got+"，此包适用于 v"+want+"，请核对 Steam 分支")
			return nil
		}
	}
	check("未核实", "游戏版本", "请确认当前游戏适用于 v"+want)
	return nil
}

func obsolete(rel string) bool {
	switch rel {
	case "runtime.pack", "runtime.sha256", "runtime-osx-arm64.pack", "runtime-osx-arm64.sha256":
		return true
	}
	return (strings.HasPrefix(rel, advisor+"-0.") && filepath.Base(rel) == rel && (strings.HasSuffix(rel, ".bin") || strings.HasSuffix(rel, ".dll"))) ||
		(strings.HasPrefix(rel, "spirenet/probes/FOOL/") && strings.HasSuffix(rel, ".frame")) ||
		(strings.Contains("/"+rel, "/__pycache__/") && strings.HasSuffix(rel, ".pyc"))
}

func fileHash(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// The builder checks this embedded copy against the same catalog used by the
// in-game recovery code. A truncated package index cannot silently drop a role.
//
//go:embed SpireNet-v2.2.sha256
var modelCatalog string

const modelDir = "spirenet/models/"

var roleNames = map[string]string{
	"IRONCLAD": "铁甲战士", "SILENT": "静默猎手", "REGENT": "储君",
	"NECROBINDER": "亡灵契约师", "DEFECT": "故障机器人", "FOOL": "愚者",
}

type weight struct{ role, name, hash string }

func requiredWeights(game string, owned files) ([]weight, error) {
	if game != "0.111.1" && game != "0.115.0" {
		return nil, fmt.Errorf("未知的模型安装分支 v%s", game)
	}
	if owned[modelDir+"SHA256SUMS"] == "" {
		return nil, errors.New("安装包缺少模型校验清单，请重新下载完整安装包")
	}
	var result []weight
	seen := map[string]bool{}
	for _, line := range strings.Split(modelCatalog, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 2 {
			return nil, errors.New("安装器内置模型清单格式错误")
		}
		hash, name := fields[0], fields[1]
		role, _, _ := strings.Cut(name, "-")
		if roleNames[role] == "" || seen[role] {
			return nil, fmt.Errorf("安装器内置角色清单异常 %s", role)
		}
		seen[role] = true
		if game == "0.111.1" && role == "FOOL" {
			continue
		}
		if owned[modelDir+name] != hash {
			return nil, fmt.Errorf("安装清单缺少%s权重或校验值不符（%s），请重新下载完整安装包", roleNames[role], name)
		}
		result = append(result, weight{roleNames[role], name, hash})
	}
	if len(seen) != len(roleNames) {
		return nil, errors.New("安装器内置角色清单不完整")
	}
	return result, nil
}

// Read the actual restored .pt files back from disk before the atomic directory
// switch. The streaming hash alone only covers the bytes sent to the writer.
func verifyWeights(stage string, expected []weight) error {
	dir := join(stage, modelDir)
	data, err := os.ReadFile(join(dir, "SHA256SUMS"))
	if err != nil {
		return fmt.Errorf("无法读取模型校验清单：%w", err)
	}
	listed := files{}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 2 || listed[fields[1]] != "" {
			return errors.New("模型校验清单有重复项或格式错误")
		}
		listed[fields[1]] = fields[0]
	}
	note("正在从磁盘重新读取 SpireNet v2.2 角色权重并核对 SHA-256……")
	for i, w := range expected {
		if listed[w.name] != w.hash {
			return fmt.Errorf("%s的模型校验清单与安装器不符（%s）", w.role, w.name)
		}
		got, err := fileHash(join(dir, w.name))
		if err != nil {
			return fmt.Errorf("无法读取%s权重 %s，请检查文件是否被拦截：%w", w.role, w.name, err)
		}
		if got != w.hash {
			return fmt.Errorf("%s权重损坏（%s），请重新下载并完整解压安装包", w.role, w.name)
		}
		check("通过", fmt.Sprintf("%d/%d %s", i+1, len(expected), w.role), w.name+"  SHA-256 "+got)
	}
	if len(listed) != len(expected) {
		return errors.New("模型清单与游戏分支不匹配，请使用对应版本的完整安装包")
	}
	note(fmt.Sprintf("角色权重已全部通过校验（%d/%d）。", len(expected), len(expected)))
	return nil
}

func updateMod(bin, resources, id string, owned files, install bool, weights []weight) error {
	if len(owned) == 0 {
		return errors.New("文件清单为空，请重新解压安装包")
	}
	mods := join(bin, "mods")
	if err := os.MkdirAll(mods, 0755); err != nil {
		return err
	}
	actual, err := filepath.EvalSymlinks(mods)
	if err != nil {
		return err
	}
	mods, err = filepath.Abs(actual)
	if err != nil {
		return err
	}
	dst := join(mods, id)
	info, err := os.Lstat(dst)
	exists := err == nil
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if exists && !info.IsDir() {
		return fmt.Errorf("目标目录不是可识别的 %s 安装，请检查 %s", id, dst)
	}
	var roots []string
	if exists {
		m := readManifest(dst, id)
		if m.ID != id && regular(join(dst, id+".json")) {
			return fmt.Errorf("无法识别已有清单，已保留 %s", dst)
		}
		if m.ID == id || install {
			roots = append(roots, dst)
		}
	}
	// Only local, top-level installs with the exact manifest ID are ours.
	if id == advisor {
		entries, e := os.ReadDir(mods)
		if e != nil {
			return e
		}
		for _, d := range entries {
			path := join(mods, d.Name())
			if !d.IsDir() || path == dst {
				continue
			}
			if exists {
				fi, e := d.Info()
				if e != nil {
					return e
				}
				if os.SameFile(info, fi) {
					continue
				}
			}
			if readManifest(path, id).ID == id {
				roots = append(roots, path)
			}
		}
	}
	if len(roots) == 0 && !install {
		fmt.Println("此位置未安装本模组。")
		return nil
	}
	temp, err := os.MkdirTemp(filepath.Dir(mods), ".advisor-install-")
	if err != nil {
		return err
	}
	keepBackup := false
	defer func() {
		if !keepBackup {
			_ = os.RemoveAll(temp)
		}
	}()
	stage := join(temp, "new")
	if err = os.Mkdir(stage, 0755); err != nil {
		return err
	}
	archive := join(temp, "extras")
	for _, root := range roots {
		recognized := readManifest(root, id).ID == id
		err = filepath.WalkDir(root, func(path string, d fs.DirEntry, e error) error {
			if e != nil {
				return e
			}
			if path == root {
				return nil
			}
			rel, e := filepath.Rel(root, path)
			if e != nil {
				return e
			}
			if d.Type()&os.ModeSymlink != 0 {
				return fmt.Errorf("目录中含有链接，请先移出：%s", path)
			}
			if d.IsDir() {
				return nil
			}
			if _, ok := owned[filepath.ToSlash(rel)]; ok {
				if !recognized {
					return fmt.Errorf("目标文件已存在但模组清单无法识别：%s", path)
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return fmt.Errorf("无法迁移特殊文件：%s", path)
			}
			name := filepath.ToSlash(rel)
			target := join(stage, rel)
			preserveOutside := false
			if recognized && id == advisor {
				if obsolete(name) {
					return nil
				}
				if hashes := retiredFiles[name]; len(hashes) > 0 {
					sum, e := fileHash(path)
					if e != nil {
						return e
					}
					for _, old := range hashes {
						if sum == old {
							return nil
						}
					}
				}
				// Keep unfamiliar old executable files out of the new mod search path.
				switch strings.ToLower(filepath.Ext(name)) {
				case ".dll", ".pck", ".py", ".pyd", ".exe", ".so", ".dylib":
					preserveOutside = true
				}
			}
			if regular(target) {
				a, e := fileHash(path)
				if e != nil {
					return e
				}
				b, e := fileHash(target)
				if e != nil {
					return e
				}
				if a == b {
					return nil
				}
				preserveOutside = true
			}
			if preserveOutside {
				target = join(archive, filepath.Base(root), rel)
			}
			_, e = copyFile(path, target)
			return e
		})
		if err != nil {
			return err
		}
	}
	if install {
		for rel, want := range owned {
			local, e := filepath.Localize(rel)
			if e != nil || !filepath.IsLocal(local) {
				return errors.New("安装包文件路径无效")
			}
			src, target := join(resources, id, local), join(stage, local)
			have, e := installFile(src, target)
			if e == nil && have != want {
				e = fmt.Errorf("%s 校验失败，预期 %s，实际 %s", src, want, have)
			}
			if e != nil {
				if err := restoreFile(src, target, id, rel, want, roots, weights, e); err != nil {
					return err
				}
			}
		}
		if len(weights) > 0 {
			if first := verifyWeights(stage, weights); first != nil {
				// A scanner or another process may have changed a staged file
				// after it was written. Retry just the affected files once.
				note("磁盘复查失败，正在重新还原异常文件。")
				paths := []string{modelDir + "SHA256SUMS"}
				for _, w := range weights {
					paths = append(paths, modelDir+w.name)
				}
				for _, rel := range paths {
					dst, src, want := join(stage, rel), join(resources, id, rel), owned[rel]
					if got, e := fileHash(dst); e == nil && got == want {
						continue
					}
					if e := os.Remove(dst); e != nil && !os.IsNotExist(e) {
						return errors.Join(first, e)
					}
					got, e := installFile(src, dst)
					if e == nil && got == want {
						continue
					}
					if e == nil {
						e = fmt.Errorf("%s 校验失败，预期 %s，实际 %s", src, want, got)
					}
					if e = restoreFile(src, dst, id, rel, want, roots, weights, e); e != nil {
						return errors.Join(first, e)
					}
				}
				if err := verifyWeights(stage, weights); err != nil {
					return fmt.Errorf("模型检查失败，未替换已有 Advisor 安装：%w", errors.Join(first, err))
				}
			}
		}
	}
	entries, err := os.ReadDir(stage)
	if err != nil {
		return err
	}
	backup := func(i int) string { return join(temp, fmt.Sprintf("old-%d", i)) }
	rollback := func(n int, cause error) error {
		for i := n - 1; i >= 0; i-- {
			if e := os.Rename(backup(i), roots[i]); e != nil {
				keepBackup = true
			}
		}
		if keepBackup {
			return fmt.Errorf("无法完整还原，原文件保存在 %s：%w", temp, cause)
		}
		return cause
	}
	for i, root := range roots {
		if err = os.Rename(root, backup(i)); err != nil {
			return rollback(i, fmt.Errorf("无法替换目录，请退出游戏后重试：%w", err))
		}
	}
	if _, e := os.Stat(archive); e == nil {
		saved := temp + "-preserved"
		if err = os.Rename(archive, saved); err != nil {
			return rollback(len(roots), err)
		}
		check("保留", "额外文件另存位置", saved)
	} else if !os.IsNotExist(e) {
		return rollback(len(roots), e)
	}
	if len(entries) > 0 {
		if err = os.Rename(stage, dst); err != nil {
			return rollback(len(roots), err)
		}
	}
	if id == advisor && len(roots) > 0 {
		fmt.Printf("已清理本地旧安装（%d 个目录）。\n", len(roots))
	}
	return nil
}

// RuntimeFiles.Initialize uses Godot's user://SpireCoach. The game uses
// SlayTheSpire2 under Roaming AppData (Windows) or Application Support (Mac).
func checkCacheAccess(cache string) error {
	for _, dir := range []string{cache, join(cache, "models", "SpireNet"), join(cache, "models", "AlphaDefect")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		probe, err := os.CreateTemp(dir, ".advisor-access-*")
		if err != nil {
			return err
		}
		if _, err := probe.Write([]byte{1}); err != nil {
			_ = probe.Close()
			_ = os.Remove(probe.Name())
			return err
		}
		if err := probe.Close(); err != nil {
			_ = os.Remove(probe.Name())
			return err
		}
		if _, err := os.ReadFile(probe.Name()); err != nil {
			_ = os.Remove(probe.Name())
			return err
		}
		if err := os.Remove(probe.Name()); err != nil {
			return err
		}
	}
	return nil
}

func permissionFolder(fallback string, err error) string {
	path := fallback
	var fileErr *os.PathError
	if errors.As(err, &fileErr) {
		path = fileErr.Path
	}
	for {
		if info, e := os.Stat(path); e == nil && info.IsDir() {
			return path
		}
		parent := filepath.Dir(path)
		if parent == path {
			return fallback
		}
		path = parent
	}
}

func grantCacheAccess(folder string) error {
	if runtime.GOOS == "windows" {
		account, err := user.Current()
		if err != nil {
			return err
		}
		return exec.Command(join(os.Getenv("SystemRoot"), "System32", "icacls.exe"), folder,
			"/grant", "*"+account.Uid+":(OI)(CI)M", "/L").Run()
	}
	info, err := os.Stat(folder)
	if err != nil {
		return err
	}
	return os.Chmod(folder, info.Mode()|0700)
}

func prepareCache(cache string) error {
	probe := func() error { return checkCacheAccess(cache) }
	err := probe()
	if !errors.Is(err, fs.ErrPermission) {
		return err
	}
	folder := permissionFolder(cache, err)
	// Only change an existing, non-redirected model cache directory. Parents
	// such as the game save directory require the player's system settings.
	real, resolveErr := filepath.EvalSymlinks(folder)
	if resolveErr == nil && real == folder && (folder == cache || folder == join(cache, "models") || folder == join(cache, "models", "AlphaDefect") || folder == join(cache, "models", "SpireNet")) {
		permission, settings := "修改", "属性 → 安全 → 编辑"
		if runtime.GOOS == "darwin" {
			permission, settings = "读与写", "显示简介 → 共享与权限"
		}
		fmt.Printf("缓存写入检查未通过。可授权安装器修复当前账户对此目录的访问。\n%s\n", folder)
		if ask("是否自动为当前账户授予此权限？输入 1 授权，回车取消。") != "1" {
			return err
		}
		if err := grantCacheAccess(folder); err != nil {
			fmt.Printf("自动调整失败，请在「%s」中手动设置「%s」权限。%v\n", settings, permission, err)
		} else if retry := probe(); retry == nil {
			check("已修复", "缓存访问已恢复", folder)
			return nil
		}
	}
	return withFolderAccess(cache, probe)
}

func openPermissions(dir string) error {
	if runtime.GOOS == "windows" {
		// Pass the path as data, including spaces and shell metacharacters.
		const showProperties = `
Add-Type -Namespace Win32 -Name Shell -MemberDefinition @'
[System.Runtime.InteropServices.DllImport("shell32.dll", CharSet=System.Runtime.InteropServices.CharSet.Unicode, ExactSpelling=true)]
public static extern bool SHObjectProperties(System.IntPtr hwnd, uint type, string path, string page);
'@
if (-not [Win32.Shell]::SHObjectProperties([IntPtr]::Zero, 2, $env:ADVISOR_PERMISSION_FOLDER, $null)) { exit 1 }`
		cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-STA", "-Command", showProperties)
		cmd.Env = append(os.Environ(), "ADVISOR_PERMISSION_FOLDER="+dir)
		return cmd.Run()
	}
	const showInfo = `on run argv
	set targetFolder to POSIX file (item 1 of argv) as alias
	tell application "Finder"
		open information window of targetFolder
		activate
	end tell
end run`
	return exec.Command("/usr/bin/osascript", "-e", showInfo, dir).Run()
}

func withFolderAccess(dir string, operation func() error) error {
	for {
		err := operation()
		if !errors.Is(err, fs.ErrPermission) {
			return err
		}
		folder := permissionFolder(dir, err)
		attempts = append(attempts, err.Error())
		check("需处理", "无法读写目录，请检查文件占用或授权", folder)
		if ask("输入 1 打开文件夹权限设置，回车取消安装：") != "1" {
			return err
		}
		if runtime.GOOS == "windows" {
			fmt.Println("在「属性 → 安全」中为玩游戏的账户允许所需的访问。读取安装包需要「读取和执行」，安装和模型缓存目录需要「修改」。")
		} else {
			fmt.Println("在「显示简介 → 共享与权限」中为玩游戏的账户设置权限。安装包需要读取，安装和模型缓存目录需要读与写。")
		}
		if openErr := openPermissions(folder); openErr != nil {
			fmt.Printf("无法打开系统窗口，请手动打开上面的文件夹设置权限：%v\n", openErr)
		}
		if ask("调整后输入 1 重新检查，回车取消安装：") != "1" {
			return err
		}
	}
}

const vcURL = "https://aka.ms/vc14/vc_redist.x64.exe"
const vcBaseline = "14.52.37025.0"

// Only query metadata in PowerShell. No downloaded script is evaluated.
func inspectVC(file string) (string, error) {
	script := `$ErrorActionPreference='Stop'
    if ($env:ADVISOR_VC_FILE) {
        $sig=Get-AuthenticodeSignature -LiteralPath $env:ADVISOR_VC_FILE
        if ($sig.Status -ne 'Valid' -or $sig.SignerCertificate.Subject -notmatch '(^|, )CN=Microsoft Corporation(,|$)'){exit 3}
        (Get-Item -LiteralPath $env:ADVISOR_VC_FILE).VersionInfo.ProductVersion
    } else {
        $r=Get-ItemProperty 'HKLM:\SOFTWARE\Microsoft\VisualStudio\14.0\VC\Runtimes\x64' -ErrorAction SilentlyContinue
        if ($r.Installed -eq 1 -and (Test-Path "$env:SystemRoot\System32\vcruntime140.dll") -and (Test-Path "$env:SystemRoot\System32\msvcp140.dll")){$r.Version}else{'0.0.0.0'}
    }`
	cmd := exec.Command(join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe"), "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.Env = append(os.Environ(), "ADVISOR_VC_FILE="+file, "PSModulePath="+join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "Modules"))
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	value := strings.TrimLeft(strings.TrimSpace(string(out)), "vV")
	if err != nil || !regexp.MustCompile(`^[0-9]+(\.[0-9]+){2,3}$`).MatchString(value) {
		return "", fmt.Errorf("无法验证微软签名或读取 VC++ x64 版本 (%v, %q)", err, value)
	}
	return value, nil
}

func downloadVC(path string) error {
	client := http.Client{Timeout: 90 * time.Second}
	return downloadVCFrom(&client, vcURL, path)
}

func downloadVCFrom(client *http.Client, url, path string) error {
	retry, err := fetchVC(client, url, path)
	if err != nil && retry {
		check("重试", "微软 VC++ x64 下载中断", err.Error())
		_, err = fetchVC(client, url, path)
	}
	return err
}

func fetchVC(client *http.Client, url, path string) (bool, error) {
	res, err := client.Get(url)
	if err != nil {
		return true, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.Request.URL.Scheme != "https" {
		return res.StatusCode == http.StatusRequestTimeout || res.StatusCode >= 500, fmt.Errorf("微软下载失败 %s", res.Status)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return false, err
	}
	const maxSize = 64 << 20
	n, err := io.Copy(f, io.LimitReader(res.Body, maxSize+1))
	closeErr := f.Close()
	if err != nil {
		var diskErr *os.PathError
		retry := closeErr == nil && !errors.As(err, &diskErr)
		if retry {
			if cleanupErr := os.Remove(path); cleanupErr != nil {
				return false, errors.Join(err, cleanupErr)
			}
		}
		return retry, err
	}
	if n == 0 || n > maxSize || (res.ContentLength >= 0 && n != res.ContentLength) {
		return false, fmt.Errorf("微软安装程序下载不完整或大小异常：收到 %d 字节，响应长度 %d", n, res.ContentLength)
	}
	return false, closeErr
}

func vcAtLeast(a, b string) bool {
	parse := func(s string) ([4]int, bool) {
		var v [4]int
		parts := strings.Split(strings.TrimLeft(s, "vV"), ".")
		if len(parts) < 3 || len(parts) > 4 {
			return v, false
		}
		for i, p := range parts {
			n, err := strconv.Atoi(p)
			if err != nil || n < 0 {
				return v, false
			}
			v[i] = n
		}
		return v, true
	}
	x, ok := parse(a)
	y, valid := parse(b)
	if !ok || !valid {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return true
}

func updateVC(inspect func(string) (string, error), download func(string) error, install func(string) (int, error)) error {
	old, err := inspect("")
	if err != nil {
		return err
	}
	check("检测", "微软 VC++ x64 本机版本", old)
	if vcAtLeast(old, vcBaseline) {
		check("通过", "微软 VC++ x64", "本机已满足要求，无需下载。")
		return nil
	}
	dir, err := os.MkdirTemp("", "AdvisorVC-")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	file := join(dir, "vc_redist.x64.exe")
	defer os.Remove(file)
	fmt.Println("正在从微软下载 VC++ x64 安装程序，下载后将验证数字签名并比较版本……")
	if err = download(file); err != nil {
		return err
	}
	latest, err := inspect(file)
	if err != nil {
		return err
	}
	if !vcAtLeast(latest, vcBaseline) {
		return fmt.Errorf("微软安装文件版本 %s 低于所需版本 %s（本机 %s）", latest, vcBaseline, old)
	}
	check("通过", "微软数字签名", latest)
	fmt.Println("正在安装 VC++ x64。请确认 Windows 授权提示。不会自动重启。")
	code, err := install(file)
	if code == 3010 || code == 1641 {
		check("需处理", "运行库要求重启", "请保存工作后手动重启 Windows。")
		return nil
	}
	current, readErr := inspect("")
	if readErr == nil && vcAtLeast(current, vcBaseline) {
		check("已修复", "微软 VC++ x64 已更新", current)
		return nil
	}
	return fmt.Errorf("运行库更新未通过复查：安装前 %s，安装后 %q，所需 %s，下载版本 %s，退出码 %d（安装 %v，复查 %v）", old, current, vcBaseline, latest, code, err, readErr)
}

func ensureVC() error {
	if runtime.GOOS != "windows" {
		return nil
	}
	err := updateVC(inspectVC, downloadVC, func(file string) (int, error) {
		cmd := exec.Command(file, "/install", "/passive", "/norestart")
		err := cmd.Run()
		if cmd.ProcessState == nil {
			return -1, err
		}
		return cmd.ProcessState.ExitCode(), err
	})
	if err != nil {
		return fmt.Errorf("VC++ x64 检查或安装失败，请从微软修复后重试 %s (%w)", vcURL, err)
	}
	return nil
}

func run() error {
	note("AI 决策学习安装检测清单")
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	resources := filepath.Dir(exe)
	if runtime.GOOS == "windows" {
		resources = join(resources, "安装资源")
	}
	b, err := loadPackage(resources)
	if err != nil {
		return err
	}
	attempts = append(attempts, fmt.Sprintf("Advisor %s / 游戏 %s / %s / %s\n%s", b.Version, b.GameVersion, runtime.GOOS, runtime.GOARCH, resources))
	currentStep = "定位游戏和检查版本"
	if b.Platform != runtime.GOOS {
		return errors.New("安装包与操作系统不匹配")
	}
	check("通过", "安装器平台", runtime.GOOS+" / "+runtime.GOARCH)
	check("目标", "Advisor "+b.Version, "游戏 v"+b.GameVersion)
	if b.ReuseWeights {
		note("这是不含模型权重的更新包。请保留旧版，直接选择安装或更新。首次安装建议使用完整包。")
	}
	if len(os.Args) == 2 && os.Args[1] == "--verify-package" {
		// Exercise the packaged executable in a disposable game directory.
		// No Steam discovery, system install, authorization prompt or download.
		currentStep = "离线核验安装包"
		weights, e := requiredWeights(b.GameVersion, b.Files[advisor])
		if e != nil {
			return e
		}
		tmp, e := os.MkdirTemp("", "Advisor-package-test-")
		if e != nil {
			return e
		}
		defer os.RemoveAll(tmp)
		check("离线核验", "临时目录", "不检测真实游戏、系统运行库或玩家缓存")
		inspectResources(tmp, resources, b, weights, true)
		if e = updateMod(tmp, resources, base, b.Files[base], true, nil); e != nil {
			return e
		}
		if b.ReuseWeights {
			// Only this disposable offline check omits external weights.
			// Real installations always stage and verify the full catalog.
			for _, w := range weights {
				delete(b.Files[advisor], modelDir+w.name)
			}
			weights = nil
			note("离线检查更新包内文件。角色权重将在实际安装时逐个核验。")
		}
		return updateMod(tmp, resources, advisor, b.Files[advisor], true, weights)
	}
	fmt.Printf("AI 决策学习 %s    游戏 v%s\n\n", b.Version, b.GameVersion)
	libs := libraries(steamRoots())
	bin, err := selectGame(libs)
	if err != nil {
		return err
	}
	if bin == "" {
		note("已取消选择游戏。")
		return nil
	}
	for p := bin; filepath.Dir(p) != p; p = filepath.Dir(p) {
		if strings.EqualFold(filepath.Base(p), "steamapps") {
			libs = distinct(append(libs, filepath.Dir(p)))
			break
		}
	}
	check("目标", "游戏目录", bin)
	fmt.Println("1. 安装或更新\n2. 卸载 AI 决策学习\n0. 退出")
	choice := ask("请选择：")
	if choice == "0" || choice == "" {
		return nil
	}
	if choice != "1" && choice != "2" {
		return errors.New("选项无效")
	}
	var weights []weight
	if choice == "1" {
		if err := checkGame(bin, b.GameVersion); err != nil {
			return err
		}
		weights, err = requiredWeights(b.GameVersion, b.Files[advisor])
		if err != nil {
			return err
		}
		config, err := os.UserConfigDir()
		if err != nil {
			return fmt.Errorf("无法定位当前玩家的模型缓存：%w", err)
		}
		cache := join(config, "SlayTheSpire2", "SpireCoach")
		fmt.Printf("安装需要读取安装资源和本机已有模型、写入游戏模组目录 %s，并读写当前玩家的模型缓存 %s。\n", join(bin, "mods"), cache)
		fmt.Println("仅当本机没有校验通过的副本时，才从 SpireNet 官方 GitHub 补下对应角色的权重。不会上传存档或报错。")
		if ask("允许上述操作，并在 Windows 上从微软检查和按需更新 VC++ x64？输入 1 允许，回车取消：") != "1" {
			return nil
		}
		allowModelDownload = true
		currentStep = "检查安装位置和游戏进程"
		locationErr := inspectLocations(bin, resources, libs)
		inspectResources(bin, resources, b, weights, false)
		if locationErr != nil {
			return locationErr
		}
		if running, e := gameRunning(bin); e != nil {
			check("未核实", "游戏进程", "请确认已退出游戏。"+e.Error())
		} else if running {
			return errors.New("所选目录的游戏仍在运行，请正常退出游戏后重新安装")
		} else {
			check("通过", "游戏进程", "未发现所选目录中的游戏正在运行")
		}
		currentStep = "检查微软 VC++ x64"
		if runtime.GOOS != "windows" {
			check("跳过", "VC++ x64", "仅 Windows 需要")
		}
		if err := ensureVC(); err != nil {
			return fmt.Errorf("微软 VC++ x64 检查或更新未完成：%w", err)
		}
		currentStep = "准备模型缓存"
		if err := prepareCache(cache); err != nil {
			local, locErr := os.UserCacheDir()
			if locErr == nil {
				locErr = checkCacheAccess(join(local, "SpireCoach", "runtime"))
			}
			if locErr != nil {
				return fmt.Errorf("模型缓存访问检查失败：%w", errors.Join(err, locErr))
			}
			attempts = append(attempts, err.Error())
			check("已切换", "备用缓存可写", join(local, "SpireCoach", "runtime"))
		} else {
			check("通过", "主缓存读写", cache)
		}
	}
	currentStep = "准备游戏目录"
	lock := join(bin, ".ai-advisor-install-lock")
	acquire := func() error { return os.Mkdir(lock, 0700) }
	if choice == "1" {
		err = withFolderAccess(bin, acquire)
	} else {
		err = acquire()
	}
	if err != nil {
		return fmt.Errorf("无法开始操作。请检查目录权限或其他安装器；若上次异常退出，可在关闭安装器后移除 %s：%w", lock, err)
	}
	defer os.Remove(lock)
	check("通过", "安装目录写入和安装锁", bin)
	if choice == "2" {
		currentStep = "卸载 Advisor"
		if ask("确认卸载？共享 BaseLib 和游戏存档会保留。输入 1 确认：") != "1" {
			return nil
		}
		if err = updateMod(bin, resources, advisor, b.Files[advisor], false, nil); err != nil {
			return err
		}
		fmt.Println("卸载完成。")
		return nil
	}
	mods := join(bin, "mods")
	currentStep = "检查或安装 BaseLib"
	var found []dependency
	err = withFolderAccess(mods, func() error {
		var scanErr error
		found, scanErr = findBase(mods, libs, b.BaseVersion)
		return scanErr
	})
	if err != nil {
		return err
	}
	for _, dep := range found {
		status := "需更新"
		if dep.usable {
			status = "通过"
		}
		check(status, "BaseLib "+dep.version, dep.path)
	}
	if len(found) > 1 {
		return errors.New("检测到多份 BaseLib，请只保留一份后再安装")
	}
	if len(found) == 0 || !found[0].usable {
		check("需选择", "BaseLib", "需要 "+b.BaseVersion+" 或更高版本")
		fmt.Printf("需要完整的 BaseLib %s 或更高版本。\n1. 打开 Steam 创意工坊订阅或更新\n2. 使用随包 BaseLib %s\n0. 取消\n", b.BaseVersion, b.BaseVersion)
		switch ask("请选择：") {
		case "1":
			fmt.Println(workshop)
			var cmd *exec.Cmd
			if runtime.GOOS == "windows" {
				cmd = exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", workshop)
			} else {
				cmd = exec.Command("open", workshop)
			}
			if err = cmd.Start(); err != nil {
				return err
			}
			fmt.Println("请等待 Steam 完成下载，再次运行安装器。")
			return nil
		case "2":
			if len(found) > 0 && !strings.EqualFold(found[0].path, join(bin, "mods", base)) {
				return errors.New("已有其他位置的 BaseLib，请先更新或移除该副本，再安装随包版本")
			}
			if err = withFolderAccess(mods, func() error { return updateMod(bin, resources, base, b.Files[base], true, nil) }); err != nil {
				return err
			}
			check("已安装", "BaseLib "+b.BaseVersion, join(mods, base))
		default:
			return nil
		}
	}
	fmt.Println("正在复制并校验模组、模型和运行环境……")
	currentStep = "安装和校验 Advisor"
	if err = withFolderAccess(mods, func() error { return updateMod(bin, resources, advisor, b.Files[advisor], true, weights) }); err != nil {
		return err
	}
	check("完成", "已安装权重目录", join(mods, advisor, modelDir))
	note("安装完成。请启动游戏，在模组列表中确认启用。")
	return nil
}
func remedy(err error) string {
	s := strings.ToLower(err.Error())
	switch {
	case strings.Contains(s, "仍在运行"):
		return "请正常退出所选目录的游戏，再运行安装或更新。"
	case strings.Contains(s, "移到 mods 外"):
		return "将上面列出的解压包移到游戏目录外，保留下载文件，再运行新版顶层安装器。"
	case strings.Contains(s, "无法识别已有清单") || strings.Contains(s, "模组清单无法识别"):
		return "安装器保留了无法确认归属的目录。退出游戏，将该模组目录移到 mods 外备份，再运行安装器。"
	case strings.Contains(s, "游戏是 v") || strings.Contains(s, "操作系统不匹配") || strings.Contains(s, "有效的游戏目录"):
		return "请在 Steam 核对游戏分支和安装位置，再选择对应系统及游戏版本的安装包。"
	case strings.Contains(s, "安装锁") || strings.Contains(s, "上次异常退出"):
		return "请先关闭其他安装器。仅在确认没有安装任务后，按上方提示处理残留的安装锁。"
	case strings.Contains(s, "disk full") || strings.Contains(s, "no space") || strings.Contains(s, "空间不足") || strings.Contains(s, "not enough space"):
		return "请在游戏、系统临时目录所在磁盘腾出空间，再运行安装器。"
	case errors.Is(err, fs.ErrPermission) || strings.Contains(s, "being used") || strings.Contains(s, "另一个进程"):
		return "退出游戏和其他安装器，检查报错路径是否被占用、被隔离或不可写，然后重试。"
	case strings.Contains(s, "vc++") || strings.Contains(s, "微软签名"):
		return "检查网络和系统时间，从微软下载 x64 运行库并完成安装或修复，再运行安装器。不要运行签名无效的文件。\n" + vcURL
	case strings.Contains(s, "github") || strings.Contains(s, "权重"):
		return "检查网络、隔离记录和可用空间。也可将对应游戏分支的完整包重新解压到 mods 外，运行顶层安装器。不要单独改名或混用其他角色文件。"
	case strings.Contains(s, "自动恢复") || strings.Contains(s, "清单") || strings.Contains(s, "校验"):
		return "将对应系统和游戏分支的完整安装包重新解压到新的目录，保留安装器旁的安装资源，再运行安装或更新。"
	case strings.Contains(s, "baselib"):
		return "检查 BaseLib 版本和实际加载位置，只保留一份可用的依赖，再运行安装器。"
	case strings.Contains(s, "选项无效") || strings.Contains(s, "请先") || strings.Contains(s, "请检查") || strings.Contains(s, "请退出"):
		return "按上面的提示处理后重新运行安装器。"
	default:
		return ""
	}
}

func saveChecklist(pattern, text string) string {
	f, e := os.CreateTemp("", pattern)
	if e != nil {
		return ""
	}
	_, writeErr := f.WriteString(text)
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		return ""
	}
	return f.Name()
}

func reportFailure(err error) {
	help := remedy(err)
	summary := "[需要操作] " + help
	if help == "" {
		summary = "[需要反馈] 请将完整错误和复现步骤反馈给作者。发送前可遮住用户名和个人目录。"
	}
	text := fmt.Sprintf("操作未完成（%s）\n%s\n\n完整错误\n%+v\n\n环境与处理记录\n%s\n", currentStep, summary, err, strings.Join(attempts, "\n"))
	path := saveChecklist("Advisor-install-error-*.txt", text)
	if help != "" {
		first, _, _ := strings.Cut(err.Error(), "\n")
		fmt.Fprintf(os.Stderr, "[需要操作] %s\n%s\n%s\n", currentStep, first, help)
		if path == "" {
			fmt.Fprintln(os.Stderr, text)
		}
	} else {
		fmt.Fprintln(os.Stderr, text)
	}
	if path != "" {
		fmt.Fprintln(os.Stderr, "检测清单和完整错误已保存到", path)
	}
}

func main() {
	err := run()
	if err != nil {
		reportFailure(err)
	} else if len(attempts) > 0 {
		if path := saveChecklist("Advisor-install-check-*.txt", strings.Join(attempts, "\n")+"\n"); path != "" {
			fmt.Println("检测清单已保存到", path)
		}
	}
	if len(os.Args) != 2 || os.Args[1] != "--verify-package" {
		ask("按回车关闭。")
	}
	if err != nil {
		os.Exit(1)
	}
}
