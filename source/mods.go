package main

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

type Mod struct {
	File    string   `json:"file"`
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Version string   `json:"version"`
	Loaders []string `json:"loaders"`
	MC      string   `json:"mc"`   // требование мода как написано
	MCVer   string   `json:"mcv"`  // версия, вынутая из требования
	Side    string   `json:"side"` // both | client | server
	Size    int64    `json:"size"`
	Warn    string   `json:"warn"`
	Off     bool     `json:"off"`
}

func readEntry(z *zip.Reader, name string) []byte {
	f, err := z.Open(name)
	if err != nil {
		return nil
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, 2<<20))
	return b
}

var (
	tomlID   = regexp.MustCompile(`(?m)^\s*modId\s*=\s*["']([^"']+)["']`)
	tomlName = regexp.MustCompile(`(?m)^\s*displayName\s*=\s*["']([^"']+)["']`)
	tomlVer  = regexp.MustCompile(`(?m)^\s*version\s*=\s*["']([^"']+)["']`)
	tomlDep  = regexp.MustCompile(`(?s)modId\s*=\s*["']minecraft["'].*?versionRange\s*=\s*["']([^"']+)["']`)
	mcRe     = regexp.MustCompile(`(?:1\.\d+(?:\.\d+)?|2[6-9]\.\d+(?:\.\d+)?)`)
)

func inspectJar(path string) (Mod, error) {
	m := Mod{File: filepath.Base(path), Side: "both", Loaders: []string{}}
	st, err := os.Stat(path)
	if err != nil {
		return m, err
	}
	m.Size = st.Size()
	zr, err := zip.OpenReader(path)
	if err != nil {
		return m, errors.New("это не jar-файл или он битый")
	}
	defer zr.Close()
	z := &zr.Reader
	if b := readEntry(z, "fabric.mod.json"); b != nil {
		var f struct {
			ID, Name, Version, Environment string
			Depends                        map[string]any
		}
		// В некоторых модах внутри строк стоят настоящие переводы строк — это не JSON, но Fabric их терпит.
		b = bytes.ReplaceAll(bytes.ReplaceAll(b, []byte("\r"), nil), []byte("\n"), []byte(" "))
		if json.Unmarshal(b, &f) == nil {
			m.ID, m.Name, m.Version = f.ID, f.Name, f.Version
			if f.Environment == "client" {
				m.Side = "client"
			}
			switch d := f.Depends["minecraft"].(type) {
			case string:
				m.MC = d
			case []any:
				var p []string
				for _, x := range d {
					p = append(p, fmt.Sprint(x))
				}
				m.MC = strings.Join(p, " или ")
			}
		}
		m.Loaders = append(m.Loaders, "fabric")
	}
	for _, t := range [][2]string{{"META-INF/neoforge.mods.toml", "neoforge"}, {"META-INF/mods.toml", "forge"}} {
		b := string(readEntry(z, t[0]))
		if b == "" {
			continue
		}
		m.Loaders = append(m.Loaders, t[1])
		if m.ID == "" {
			main := b
			if i := strings.Index(b, "[[dependencies"); i > 0 {
				main = b[:i]
			}
			m.ID, m.Name, m.Version = first(tomlID, main), first(tomlName, main), first(tomlVer, main)
			if strings.Contains(m.Version, "${") {
				m.Version = ""
			}
			m.MC = first(tomlDep, b)
			if strings.Contains(main, "clientSideOnly=true") || strings.Contains(main, "clientSideOnly = true") {
				m.Side = "client"
			}
		}
	}
	if len(m.Loaders) == 0 {
		if b := readEntry(z, "mcmod.info"); b != nil {
			m.Loaders = append(m.Loaders, "forge")
			var l []struct{ ModID, Name, Version, MCVersion string }
			if json.Unmarshal(b, &l) == nil && len(l) > 0 {
				m.ID, m.Name, m.Version, m.MC = l[0].ModID, l[0].Name, l[0].Version, l[0].MCVersion
			}
		}
	}
	m.MCVer = mcRe.FindString(m.MC)
	if m.Name == "" {
		m.Name = strings.TrimSuffix(m.File, ".jar")
	}
	return m, nil
}

func first(r *regexp.Regexp, s string) string {
	if m := r.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return ""
}

func has(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

var loaderName = map[string]string{"vanilla": "без модов", "fabric": "Fabric", "forge": "Forge", "neoforge": "NeoForge"}

func modWarn(s *Server, m Mod) string {
	if len(m.Loaders) == 0 {
		return "не похоже на мод: внутри нет описания"
	}
	if !has(m.Loaders, s.Loader) && !(s.Loader == "neoforge" && s.MC == "1.20.2" && has(m.Loaders, "forge")) {
		var n []string
		for _, l := range m.Loaders {
			n = append(n, loaderName[l])
		}
		return "мод для " + strings.Join(n, "/") + ", а сервер на " + loaderName[s.Loader]
	}
	// Предупреждаем только о явном несовпадении: точная версия вида "1.21.1".
	if m.MC != "" && m.MC == m.MCVer && m.MC != s.MC {
		return "мод просит Minecraft " + m.MC + ", а сервер на " + s.MC
	}
	return ""
}

type modCacheKey struct {
	path string
	size int64
	mt   time.Time
}

var modCache sync.Map

func (a *App) mods(s *Server) []Mod {
	out := []Mod{}
	dir := a.dir(s)
	for _, sub := range []string{"mods", "mods-client", "mods-off"} {
		es, _ := os.ReadDir(filepath.Join(dir, sub))
		for _, e := range es {
			if e.IsDir() || !strings.EqualFold(filepath.Ext(e.Name()), ".jar") {
				continue
			}
			p := filepath.Join(dir, sub, e.Name())
			st, err := e.Info()
			if err != nil {
				continue
			}
			k := modCacheKey{p, st.Size(), st.ModTime()}
			var m Mod
			if c, ok := modCache.Load(k); ok {
				m = c.(Mod)
			} else {
				if m, err = inspectJar(p); err != nil {
					m.Name, m.Warn = m.File, err.Error()
				} else {
					modCache.Store(k, m)
				}
			}
			m.Side = "both"
			if sub == "mods-client" {
				m.Side = "client"
			} else if has(s.ServerOnly, m.File) {
				m.Side = "server"
			}
			m.Off = sub == "mods-off"
			if m.Warn == "" {
				m.Warn = modWarn(s, m)
			}
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

func (a *App) hasMod(s *Server, id string) bool {
	for _, m := range a.mods(s) {
		if m.ID == id && !m.Off {
			return true
		}
	}
	return false
}

func cleanJarName(n string) (string, error) {
	n = filepath.Base(strings.ReplaceAll(n, "\\", "/"))
	if !strings.EqualFold(filepath.Ext(n), ".jar") || strings.ContainsAny(n, `:*?"<>|`) || strings.HasPrefix(n, ".") {
		return "", errors.New("нужен файл .jar")
	}
	return n, nil
}

// addMod кладёт проверенный jar в нужную папку и убирает старую версию того же мода.
func (a *App) addMod(s *Server, tmp, name string) (Mod, error) {
	m, err := inspectJar(tmp)
	if err != nil {
		return m, err
	}
	m.File = name
	for _, o := range a.mods(s) {
		if o.File == name || (m.ID != "" && o.ID == m.ID) {
			a.removeMod(s, o.File)
		}
	}
	sub := "mods"
	if m.Side == "client" {
		sub = "mods-client"
	}
	dst := filepath.Join(a.dir(s), sub, name)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return m, err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return m, err
	}
	m.Warn = modWarn(s, m)
	return m, nil
}

func (a *App) findMod(s *Server, file string) string {
	for _, sub := range []string{"mods", "mods-client", "mods-off"} {
		if p := filepath.Join(a.dir(s), sub, file); exists(p) {
			return p
		}
	}
	return ""
}

func (a *App) removeMod(s *Server, file string) error {
	p := a.findMod(s, file)
	if p == "" {
		return errors.New("такого мода нет")
	}
	return os.Remove(p)
}

func (a *App) moveMod(s *Server, file, sub string) error {
	p := a.findMod(s, file)
	if p == "" {
		return errors.New("такого мода нет")
	}
	dst := filepath.Join(a.dir(s), sub, file)
	if p == dst {
		return nil
	}
	os.MkdirAll(filepath.Dir(dst), 0o755)
	return os.Rename(p, dst)
}

func (a *App) setSide(s *Server, file, side string) error {
	sub := map[string]string{"both": "mods", "server": "mods", "client": "mods-client", "off": "mods-off"}[side]
	if sub == "" {
		return errors.New("неизвестный режим")
	}
	if err := a.moveMod(s, file, sub); err != nil {
		return err
	}
	var l []string
	for _, f := range s.ServerOnly {
		if f != file {
			l = append(l, f)
		}
	}
	if side == "server" {
		l = append(l, file)
	}
	s.ServerOnly = l
	return a.save(s)
}

// ---- Modrinth ----

type mrVersion struct {
	ID            string `json:"id"`
	ProjectID     string `json:"project_id"`
	VersionNumber string `json:"version_number"`
	VersionType   string `json:"version_type"`
	Files         []struct {
		URL      string            `json:"url"`
		Filename string            `json:"filename"`
		Primary  bool              `json:"primary"`
		Hashes   map[string]string `json:"hashes"`
	} `json:"files"`
	Dependencies []struct {
		ProjectID string `json:"project_id"`
		Type      string `json:"dependency_type"`
	} `json:"dependencies"`
}

func (a *App) modrinthSearch(s *Server, q string) (any, error) {
	facets := [][]string{{"project_type:mod"}, {"categories:" + s.Loader}, {"versions:" + s.MC}}
	fb, _ := json.Marshal(facets)
	var r struct {
		Hits []struct {
			ProjectID   string `json:"project_id"`
			Title       string `json:"title"`
			Description string `json:"description"`
			Icon        string `json:"icon_url"`
			Downloads   int    `json:"downloads"`
			Slug        string `json:"slug"`
			ClientSide  string `json:"client_side"`
			ServerSide  string `json:"server_side"`
		} `json:"hits"`
	}
	err := getJSON(svc("api.modrinth.com", "/v2/search?limit=20&query="+url.QueryEscape(q)+"&facets="+url.QueryEscape(string(fb))), &r)
	return r.Hits, err
}

var errNoVersion = errors.New("нет версии под этот Minecraft и загрузчик")

const fabricAPI = "P7dR8mSH"

func (a *App) modrinthInstall(s *Server, project string) ([]string, error) {
	return a.mrInstall(s, project, map[string]bool{})
}

func (a *App) mrInstall(s *Server, project string, seen map[string]bool) ([]string, error) {
	if seen[project] {
		return nil, nil
	}
	seen[project] = true
	var vs []mrVersion
	q := "?loaders=" + url.QueryEscape(`["`+s.Loader+`"]`) + "&game_versions=" + url.QueryEscape(`["`+s.MC+`"]`)
	if err := getJSON(svc("api.modrinth.com", "/v2/project/"+url.PathEscape(project)+"/version"+q), &vs); err != nil {
		return nil, err
	}
	if len(vs) == 0 {
		return nil, errNoVersion
	}
	v := vs[0]
	for _, x := range vs {
		if x.VersionType == "release" {
			v = x
			break
		}
	}
	if len(v.Files) == 0 {
		return nil, errNoVersion
	}
	f := v.Files[0]
	for _, x := range v.Files {
		if x.Primary {
			f = x
			break
		}
	}
	name, err := cleanJarName(f.Filename)
	if err != nil {
		return nil, err
	}
	u := f.URL
	if os.Getenv("PECHKA_MIRROR") != "" {
		u = svc(strings.TrimPrefix(u, "https://"), "")
	}
	tmp := filepath.Join(a.dir(s), "tmp-"+randomToken(4)+".jar")
	defer os.Remove(tmp)
	if err := download(u, tmp, f.Hashes["sha1"], a.task.bytes("Качаю "+name)); err != nil {
		return nil, err
	}
	m, err := a.addMod(s, tmp, name)
	if err != nil {
		return nil, err
	}
	added := []string{m.Name}
	for _, d := range v.Dependencies {
		if d.Type != "required" || d.ProjectID == "" || (d.ProjectID == fabricAPI && a.hasMod(s, "fabric-api")) {
			continue
		}
		more, err := a.mrInstall(s, d.ProjectID, seen)
		if err != nil {
			return added, fmt.Errorf("%s поставлен, но не нашлась его зависимость: %w", m.Name, err)
		}
		added = append(added, more...)
	}
	return added, nil
}

// ensureE4mc включает или выключает мод-туннель e4mc перед запуском.
func (a *App) ensureE4mc(s *Server) error {
	if s.Loader == "vanilla" {
		return nil
	}
	for _, m := range a.mods(s) {
		if m.ID == "e4mc" || m.ID == "e4mc_minecraft" {
			if s.UseE4mc {
				return a.setSide(s, m.File, "both")
			}
			return a.setSide(s, m.File, "off")
		}
	}
	if !s.UseE4mc {
		return nil
	}
	_, err := a.modrinthInstall(s, "e4mc")
	return err
}

// ---- Набор для друга ----

func (a *App) friendMods(s *Server) []Mod {
	var out []Mod
	for _, m := range a.mods(s) {
		if !m.Off && m.Side != "server" {
			out = append(out, m)
		}
	}
	return out
}

func (a *App) packZip(s *Server, w io.Writer) error {
	zw := zip.NewWriter(w)
	for _, m := range a.friendMods(s) {
		if err := addFile(zw, a.findMod(s, m.File), m.File, zip.Store); err != nil {
			return err
		}
	}
	return zw.Close()
}

// packMR собирает .mrpack: Prism, Modrinth App и другие лаунчеры сами ставят загрузчик и моды.
func (a *App) packMR(s *Server, w io.Writer, addrs [][2]string) error {
	zw := zip.NewWriter(w)
	deps := map[string]string{"minecraft": s.MC}
	switch s.Loader {
	case "fabric":
		deps["fabric-loader"] = s.LoaderVer
	case "forge", "neoforge":
		deps[s.Loader] = s.LoaderVer
	}
	iw, err := zw.Create("modrinth.index.json")
	if err != nil {
		return err
	}
	if err := json.NewEncoder(iw).Encode(map[string]any{"formatVersion": 1, "game": "minecraft", "versionId": time.Now().Format("2006.01.02-1504"),
		"name": s.Name, "files": []any{}, "dependencies": deps}); err != nil {
		return err
	}
	for _, m := range a.friendMods(s) {
		if err := addFile(zw, a.findMod(s, m.File), "overrides/mods/"+m.File, zip.Store); err != nil {
			return err
		}
	}
	if len(addrs) > 0 {
		sw, err := zw.Create("overrides/servers.dat")
		if err != nil {
			return err
		}
		sw.Write(serversDat(addrs))
	}
	return zw.Close()
}

// serversDat пишет список серверов в формате NBT, чтобы сервер сразу был в меню у друга.
func serversDat(addrs [][2]string) []byte {
	var b bytes.Buffer
	str := func(s string) {
		if len(s) > 60000 {
			s = s[:60000]
		}
		binary.Write(&b, binary.BigEndian, uint16(len(s)))
		b.WriteString(s)
	}
	b.WriteByte(10)
	str("")
	b.WriteByte(9)
	str("servers")
	b.WriteByte(10)
	binary.Write(&b, binary.BigEndian, int32(len(addrs)))
	for _, a := range addrs {
		b.WriteByte(8)
		str("name")
		str(a[0])
		b.WriteByte(8)
		str("ip")
		str(a[1])
		b.WriteByte(0)
	}
	b.WriteByte(0)
	return b.Bytes()
}
