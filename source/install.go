package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
)

type mcVersion struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	URL  string `json:"url"`
}

var (
	manifestMu sync.Mutex
	manifest   []mcVersion
)

const minMC = "1.12.2"

func mcVersions() ([]mcVersion, error) {
	manifestMu.Lock()
	defer manifestMu.Unlock()
	if manifest != nil {
		return manifest, nil
	}
	var m struct{ Versions []mcVersion }
	if err := getJSON(svc("piston-meta.mojang.com", "/mc/game/version_manifest_v2.json"), &m); err != nil {
		return nil, err
	}
	var out []mcVersion
	for _, v := range m.Versions {
		if v.Type == "release" && cmpVer(v.ID, minMC) >= 0 {
			out = append(out, v)
		}
	}
	manifest = out
	return out, nil
}

type mcDetails struct {
	JavaVersion struct {
		MajorVersion int `json:"majorVersion"`
	} `json:"javaVersion"`
	Downloads struct {
		Server struct {
			URL  string `json:"url"`
			SHA1 string `json:"sha1"`
		} `json:"server"`
	} `json:"downloads"`
}

func mcInfo(id string) (d mcDetails, err error) {
	vs, err := mcVersions()
	if err != nil {
		return d, err
	}
	for _, v := range vs {
		if v.ID == id {
			u := v.URL
			if os.Getenv("PECHKA_MIRROR") != "" {
				u = svc(strings.TrimPrefix(u, "https://"), "")
			}
			err = getJSON(u, &d)
			return d, err
		}
	}
	return d, fmt.Errorf("версии Minecraft %s нет (поддерживаются релизы от %s)", id, minMC)
}

// javaFor подбирает LTS-версию Java, которая есть у Adoptium.
func javaFor(major int) int {
	for _, v := range []int{8, 11, 17, 21, 25} {
		if major <= v {
			return v
		}
	}
	return major
}

func (a *App) javaPath(major int) string {
	if p := os.Getenv("PECHKA_JAVA"); p != "" {
		return p
	}
	return filepath.Join(a.data, "java", fmt.Sprint(major), "bin", "java.exe")
}

func (a *App) ensureJava(major int, t *Task) (string, error) {
	java := a.javaPath(major)
	if exists(java) {
		return java, nil
	}
	arch := "x64"
	if runtime.GOARCH == "arm64" && major >= 21 {
		arch = "aarch64"
	}
	zipPath := filepath.Join(a.data, "java", fmt.Sprintf("%d.zip", major))
	var err error
	for _, kind := range []string{"jre", "jdk"} {
		u := svc("api.adoptium.net", fmt.Sprintf("/v3/binary/latest/%d/ga/windows/%s/%s/hotspot/normal/eclipse", major, arch, kind))
		err = download(u, zipPath, "", t.bytes(fmt.Sprintf("Качаю Java %d", major)))
		if !isNotFound(err) {
			break
		}
	}
	if err != nil {
		return "", fmt.Errorf("не скачалась Java %d: %w", major, err)
	}
	t.set("Распаковываю Java", -1)
	dir := filepath.Join(a.data, "java", fmt.Sprint(major))
	os.RemoveAll(dir)
	if err := unzip(zipPath, dir, "", true); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	os.Remove(zipPath)
	if !exists(java) {
		return "", errors.New("в архиве Java нет java.exe")
	}
	return java, nil
}

func fabricVersions(mc string) (loader, installer string, err error) {
	var ls []struct {
		Loader struct {
			Version string
			Stable  bool
		}
	}
	err = getJSON(svc("meta.fabricmc.net", "/v2/versions/loader/"+mc), &ls)
	if isNotFound(err) || (err == nil && len(ls) == 0) {
		return "", "", fmt.Errorf("Fabric для %s не существует", mc)
	}
	if err != nil {
		return
	}
	loader = ls[0].Loader.Version
	for _, l := range ls {
		if l.Loader.Stable {
			loader = l.Loader.Version
			break
		}
	}
	var is []struct {
		Version string
		Stable  bool
	}
	if err = getJSON(svc("meta.fabricmc.net", "/v2/versions/installer"), &is); err != nil {
		return
	}
	if len(is) == 0 {
		return "", "", errors.New("Fabric не отдал список установщиков")
	}
	installer = is[0].Version
	for _, i := range is {
		if i.Stable {
			installer = i.Version
			break
		}
	}
	return
}

func forgeVersion(mc string) (string, error) {
	var p struct{ Promos map[string]string }
	if err := getJSON(svc("files.minecraftforge.net", "/net/minecraftforge/forge/promotions_slim.json"), &p); err != nil {
		return "", err
	}
	for _, k := range []string{"-recommended", "-latest"} {
		if v := p.Promos[mc+k]; v != "" {
			return v, nil
		}
	}
	return "", fmt.Errorf("Forge для %s не существует", mc)
}

// neoPrefix: 1.21.1 → "21.1.", 1.21 → "21.0.", 26.4 → "26.4.0.", 26.4.1 → "26.4.1."
func neoPrefix(mc string) string {
	p := strings.Split(mc, ".")
	if p[0] == "1" {
		p = p[1:]
		for len(p) < 2 {
			p = append(p, "0")
		}
	} else {
		for len(p) < 3 {
			p = append(p, "0")
		}
	}
	return strings.Join(p, ".") + "."
}

func neoVersion(mc string) (string, error) {
	if cmpVer(mc, "1.20.2") < 0 {
		return "", fmt.Errorf("NeoForge начинается с 1.20.2. Для %s бери Forge", mc)
	}
	var v struct{ Versions []string }
	if err := getJSON(svc("maven.neoforged.net", "/api/maven/versions/releases/net/neoforged/neoforge"), &v); err != nil {
		return "", err
	}
	if r := pickNeo(v.Versions, mc); r != "" {
		return r, nil
	}
	return "", fmt.Errorf("NeoForge для %s не существует", mc)
}

func pickNeo(vs []string, mc string) string {
	pre := neoPrefix(mc)
	best, beta := "", ""
	for _, s := range vs {
		if !strings.HasPrefix(s, pre) {
			continue
		}
		if strings.ContainsAny(s, "-+") {
			if !strings.Contains(s, "alpha") && (beta == "" || cmpVer(s, beta) > 0) {
				beta = s
			}
		} else if best == "" || cmpVer(s, best) > 0 {
			best = s
		}
	}
	if best == "" {
		return beta
	}
	return best
}

// install готовит папку сервера: Java, ядро, загрузчик модов.
func (a *App) install(orig *Server, t *Task) error {
	c := *orig // работаем с копией: панель в это время читает оригинал
	s := &c
	t.set("Узнаю, что нужно для "+s.MC, -1)
	info, err := mcInfo(s.MC)
	if err != nil {
		return err
	}
	major := info.JavaVersion.MajorVersion
	if major == 0 {
		major = 8
	}
	s.Java = javaFor(major)
	java, err := a.ensureJava(s.Java, t)
	if err != nil {
		return err
	}
	dir := a.dir(s)
	switch s.Loader {
	case "vanilla":
		if cmpVer(s.MC, "1.18.1") < 0 {
			return errors.New("в чистом сервере до 1.18.1 есть опасная дыра Log4Shell. Возьми Fabric или Forge: там её закрыли")
		}
		if info.Downloads.Server.URL == "" {
			return fmt.Errorf("Mojang не выложила сервер для %s", s.MC)
		}
		u := info.Downloads.Server.URL
		if os.Getenv("PECHKA_MIRROR") != "" {
			u = svc(strings.TrimPrefix(u, "https://"), "")
		}
		if err := download(u, filepath.Join(dir, "server.jar"), info.Downloads.Server.SHA1, t.bytes("Качаю сервер Minecraft")); err != nil {
			return err
		}
		s.Launch = []string{"-jar", "server.jar"}
	case "fabric":
		l, i, err := fabricVersions(s.MC)
		if err != nil {
			return err
		}
		s.LoaderVer = l
		u := svc("meta.fabricmc.net", fmt.Sprintf("/v2/versions/loader/%s/%s/%s/server/jar", s.MC, l, i))
		if err := download(u, filepath.Join(dir, "fabric-server.jar"), "", t.bytes("Качаю Fabric")); err != nil {
			return err
		}
		s.Launch = []string{"-jar", "fabric-server.jar"}
	case "forge", "neoforge":
		if err := a.installForge(s, java, t); err != nil {
			return err
		}
	default:
		return errors.New("неизвестный загрузчик")
	}
	s.Installed = true
	if s.Loader == "fabric" && !a.hasMod(s, "fabric-api") {
		t.set("Ставлю Fabric API", -1)
		if _, err := a.modrinthInstall(s, "fabric-api"); err != nil {
			a.note("Fabric API сам не поставился: " + err.Error() + ". Найди его во вкладке «Моды».")
		}
	}
	a.mu.Lock()
	*orig = c
	a.mu.Unlock()
	return a.save(orig)
}

func (a *App) installForge(s *Server, java string, t *Task) error {
	dir := a.dir(s)
	inst := filepath.Join(dir, "installer.jar")
	var err error
	if s.Loader == "forge" {
		if s.LoaderVer, err = forgeVersion(s.MC); err != nil {
			return err
		}
		v := s.MC + "-" + s.LoaderVer
		u := svc("maven.minecraftforge.net", fmt.Sprintf("/net/minecraftforge/forge/%s/forge-%s-installer.jar", v, v))
		err = download(u, inst, "", t.bytes("Качаю Forge"))
	} else {
		if s.LoaderVer, err = neoVersion(s.MC); err != nil {
			return err
		}
		v := s.LoaderVer
		u := svc("maven.neoforged.net", fmt.Sprintf("/releases/net/neoforged/neoforge/%s/neoforge-%s-installer.jar", v, v))
		err = download(u, inst, "", t.bytes("Качаю NeoForge"))
	}
	if err != nil {
		return err
	}
	t.set("Установщик собирает сервер, это несколько минут", -1)
	cmd := exec.Command(java, "-jar", "installer.jar", "--installServer")
	cmd.Dir = dir
	hideWindow(cmd)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return err
	}
	var tail []string
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		tail = append(tail, sc.Text())
		if len(tail) > 12 {
			tail = tail[1:]
		}
		a.logLine("[установка] " + sc.Text())
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("установщик упал: %s", strings.Join(tail, " / "))
	}
	os.Remove(inst)
	os.Remove(inst + ".log")
	s.Launch, err = findForgeLaunch(dir)
	return err
}

func findForgeLaunch(dir string) ([]string, error) {
	name := "win_args.txt"
	if runtime.GOOS != "windows" {
		name = "unix_args.txt"
	}
	for _, p := range []string{"libraries/net/minecraftforge/forge/*/", "libraries/net/neoforged/neoforge/*/", "libraries/net/neoforged/forge/*/"} {
		if m, _ := filepath.Glob(filepath.Join(dir, filepath.FromSlash(p), name)); len(m) > 0 {
			rel, err := filepath.Rel(dir, m[len(m)-1])
			if err != nil {
				return nil, err
			}
			return []string{"@" + filepath.ToSlash(rel)}, nil
		}
	}
	m, _ := filepath.Glob(filepath.Join(dir, "*forge-*.jar"))
	for _, j := range m {
		if b := filepath.Base(j); !strings.Contains(b, "installer") {
			return []string{"-jar", b}, nil
		}
	}
	return nil, errors.New("установщик отработал, но файлов запуска нет")
}

// ---- server.properties ----

var propLine = regexp.MustCompile(`^\s*([^#!=:\s]+)\s*[=:]\s*(.*)$`)

func readProps(path string) map[string]string {
	m := map[string]string{}
	b, _ := os.ReadFile(path)
	for _, l := range strings.Split(string(b), "\n") {
		if x := propLine.FindStringSubmatch(strings.TrimRight(l, "\r")); x != nil {
			m[x[1]] = propUnescape(x[2])
		}
	}
	return m
}

func writeProps(path string, set map[string]string) error {
	b, _ := os.ReadFile(path)
	seen := map[string]bool{}
	var out []string
	for _, l := range strings.Split(strings.TrimRight(string(b), "\r\n"), "\n") {
		l = strings.TrimRight(l, "\r")
		if x := propLine.FindStringSubmatch(l); x != nil {
			if v, ok := set[x[1]]; ok {
				l = x[1] + "=" + propEscape(v)
				seen[x[1]] = true
			}
		}
		if l != "" {
			out = append(out, l)
		}
	}
	for k, v := range set {
		if !seen[k] {
			out = append(out, k+"="+propEscape(v))
		}
	}
	return os.WriteFile(path, []byte(strings.Join(out, "\n")+"\n"), 0o644)
}

// Старые версии читают файл как Latin-1, новые как UTF-8. \uXXXX понимают все.
func propEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r':
		case r == '\\':
			b.WriteString(`\\`)
		case r < 128:
			b.WriteRune(r)
		case r > 0xFFFF:
			r -= 0x10000
			fmt.Fprintf(&b, `\u%04X\u%04X`, 0xD800+(r>>10), 0xDC00+(r&0x3FF))
		default:
			fmt.Fprintf(&b, `\u%04X`, r)
		}
	}
	return b.String()
}

func propUnescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var q strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			if s[i] == 'u' && i+4 < len(s) {
				q.WriteString(`\u` + s[i+1:i+5])
				i += 4
				continue
			}
			if s[i] == '\\' {
				q.WriteString(`\\`)
				continue
			}
		}
		if s[i] == '"' {
			q.WriteString(`\"`)
		} else {
			q.WriteByte(s[i])
		}
	}
	var out string
	if json.Unmarshal([]byte(`"`+q.String()+`"`), &out) != nil {
		return s
	}
	return out
}
