package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"time"
)

var nickRe = regexp.MustCompile(`^[\w.*\-]{1,32}$`)

type H = map[string]any

func reply(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err != nil {
		w.WriteHeader(400)
		v = H{"error": err.Error()}
	} else if v == nil {
		v = H{"ok": true}
	}
	json.NewEncoder(w).Encode(v)
}

// panel — панель хозяина. Доступна только с этого компьютера.
func (a *App) panel() http.Handler {
	mux := http.NewServeMux()
	web, _ := fs.Sub(webFS, "web")
	mux.Handle("GET /", http.FileServerFS(web))
	mux.HandleFunc("GET /api/ping", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "pechka") })
	mux.HandleFunc("GET /api/state", a.apiState)
	mux.HandleFunc("GET /api/versions", func(w http.ResponseWriter, r *http.Request) {
		vs, err := mcVersions()
		ids := []string{}
		for _, v := range vs {
			ids = append(ids, v.ID)
		}
		reply(w, ids, err)
	})
	mux.HandleFunc("POST /api/create", a.apiCreate)
	mux.HandleFunc("POST /api/inspect", func(w http.ResponseWriter, r *http.Request) {
		tmp, name, err := a.upload(r, 300<<20)
		if err != nil {
			reply(w, nil, err)
			return
		}
		defer os.Remove(tmp)
		m, err := inspectJar(tmp)
		m.File = name
		reply(w, m, err)
	})
	mux.HandleFunc("POST /api/quit", func(w http.ResponseWriter, r *http.Request) {
		reply(w, nil, nil)
		select {
		case quit <- struct{}{}:
		default:
		}
	})
	on := func(pat string, f func(s *Server, r *http.Request) (any, error)) {
		mux.HandleFunc(pat, func(w http.ResponseWriter, r *http.Request) {
			a.mu.Lock()
			s := a.servers[r.PathValue("id")]
			a.mu.Unlock()
			if s == nil {
				reply(w, nil, errors.New("такого сервера нет"))
				return
			}
			v, err := f(s, r)
			reply(w, v, err)
		})
	}
	on("POST /api/s/{id}/start", func(s *Server, r *http.Request) (any, error) { return nil, a.start(s) })
	on("POST /api/s/{id}/stop", func(s *Server, r *http.Request) (any, error) { return nil, a.stop() })
	on("POST /api/s/{id}/cmd", func(s *Server, r *http.Request) (any, error) {
		var q struct{ Cmd string }
		if err := body(r, &q); err != nil {
			return nil, err
		}
		return nil, a.command(q.Cmd)
	})
	on("POST /api/s/{id}/player", a.apiPlayer)
	on("GET /api/s/{id}/mods", func(s *Server, r *http.Request) (any, error) { return a.mods(s), nil })
	on("POST /api/s/{id}/mods", func(s *Server, r *http.Request) (any, error) {
		if err := a.idle(s); err != nil {
			return nil, err
		}
		if s.Loader == "vanilla" {
			return nil, errors.New("это сервер без модов. Создай новый с Fabric, Forge или NeoForge")
		}
		tmp, name, err := a.upload(r, 300<<20)
		if err != nil {
			return nil, err
		}
		defer os.Remove(tmp)
		if name, err = cleanJarName(name); err != nil {
			return nil, err
		}
		return a.addMod(s, tmp, name)
	})
	on("POST /api/s/{id}/mod", func(s *Server, r *http.Request) (any, error) {
		var q struct{ File, Side string }
		if err := body(r, &q); err != nil {
			return nil, err
		}
		if err := a.idle(s); err != nil {
			return nil, err
		}
		f, err := cleanJarName(q.File)
		if err != nil {
			return nil, err
		}
		if q.Side == "delete" {
			return nil, a.removeMod(s, f)
		}
		return nil, a.setSide(s, f, q.Side)
	})
	on("GET /api/s/{id}/search", func(s *Server, r *http.Request) (any, error) { return a.modrinthSearch(s, r.FormValue("q")) })
	on("POST /api/s/{id}/get", func(s *Server, r *http.Request) (any, error) {
		var q struct{ Project string }
		if err := body(r, &q); err != nil {
			return nil, err
		}
		if err := a.idle(s); err != nil {
			return nil, err
		}
		return nil, a.job("Ставлю мод", func(t *Task) error {
			_, err := a.modrinthInstall(s, q.Project)
			return err
		})
	})
	on("GET /api/s/{id}/settings", func(s *Server, r *http.Request) (any, error) {
		return H{"props": readProps(filepath.Join(a.dir(s), "server.properties")), "server": s}, nil
	})
	on("POST /api/s/{id}/settings", a.apiSettings)
	on("GET /api/s/{id}/backups", func(s *Server, r *http.Request) (any, error) { return a.backups(s), nil })
	on("POST /api/s/{id}/backup", func(s *Server, r *http.Request) (any, error) {
		return nil, a.job("Делаю копию мира", func(t *Task) error { _, err := a.backup(s, "manual"); return err })
	})
	on("POST /api/s/{id}/restore", func(s *Server, r *http.Request) (any, error) {
		var q struct{ File string }
		if err := body(r, &q); err != nil {
			return nil, err
		}
		if err := a.idle(s); err != nil {
			return nil, err
		}
		for _, b := range a.backups(s) {
			if b.File == q.File {
				return nil, a.job("Возвращаю мир из копии", func(t *Task) error {
					return a.importWorld(s, filepath.Join(a.dir(s), "backups", b.File))
				})
			}
		}
		return nil, errors.New("такой копии нет")
	})
	on("POST /api/s/{id}/world", func(s *Server, r *http.Request) (any, error) {
		if err := a.idle(s); err != nil {
			return nil, err
		}
		tmp, _, err := a.upload(r, 8<<30)
		if err != nil {
			return nil, err
		}
		return nil, a.job("Ставлю мир", func(t *Task) error { defer os.Remove(tmp); return a.importWorld(s, tmp) })
	})
	on("POST /api/s/{id}/open", func(s *Server, r *http.Request) (any, error) { openPath(a.dir(s)); return nil, nil })
	on("POST /api/s/{id}/delete", func(s *Server, r *http.Request) (any, error) {
		var q struct{ Name string }
		if err := body(r, &q); err != nil {
			return nil, err
		}
		if err := a.idle(s); err != nil {
			return nil, err
		}
		if q.Name != s.Name {
			return nil, errors.New("название не совпало")
		}
		if err := os.RemoveAll(a.dir(s)); err != nil {
			return nil, err
		}
		a.mu.Lock()
		delete(a.servers, s.ID)
		a.mu.Unlock()
		return nil, nil
	})
	mux.HandleFunc("GET /api/s/{id}/pack/{kind}", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		s := a.servers[r.PathValue("id")]
		a.mu.Unlock()
		if s == nil {
			http.NotFound(w, r)
			return
		}
		a.servePack(w, s, r.PathValue("kind"))
	})
	return a.guard(mux)
}

// guard не даёт чужим сайтам в браузере управлять панелью.
func (a *App) guard(h http.Handler) http.Handler {
	ok := map[string]bool{fmt.Sprintf("127.0.0.1:%d", panelPort): true, fmt.Sprintf("localhost:%d", panelPort): true}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ok[r.Host] || (r.Method != "GET" && r.Header.Get("X-Pechka") != "1") {
			http.Error(w, "нельзя", 403)
			return
		}
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: https://cdn.modrinth.com; style-src 'self' 'unsafe-inline'")
		defer func() {
			if e := recover(); e != nil {
				fmt.Println(e, string(debug.Stack()))
				reply(w, nil, errors.New("внутренняя ошибка Печки"))
			}
		}()
		h.ServeHTTP(w, r)
	})
}

func body(r *http.Request, v any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v)
}

// idle проверяет, что сервер стоит и им никто не занят.
func (a *App) idle(s *Server) error {
	if a.running(s) {
		return errors.New("сначала останови сервер")
	}
	a.task.mu.Lock()
	defer a.task.mu.Unlock()
	if a.task.Active {
		return errors.New("подожди, ещё не закончилось: " + a.task.Title)
	}
	return nil
}

func (a *App) upload(r *http.Request, limit int64) (path, name string, err error) {
	mr, err := r.MultipartReader()
	if err != nil {
		return "", "", err
	}
	for {
		p, err := mr.NextPart()
		if err != nil {
			return "", "", errors.New("файл не пришёл")
		}
		if p.FileName() == "" {
			continue
		}
		f, err := os.CreateTemp(a.data, "upload-*")
		if err != nil {
			return "", "", err
		}
		n, err := io.Copy(f, io.LimitReader(p, limit+1))
		if e := f.Close(); err == nil {
			err = e
		}
		if err == nil && n > limit {
			err = errors.New("файл слишком большой")
		}
		if err != nil {
			os.Remove(f.Name())
			return "", "", err
		}
		return f.Name(), p.FileName(), nil
	}
}

func (a *App) apiState(w http.ResponseWriter, r *http.Request) {
	since, _ := strconv.Atoi(r.FormValue("since"))
	a.mu.Lock()
	list := []*Server{}
	for _, s := range a.servers {
		c := *s
		list = append(list, &c)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	open := false
	if a.cur != nil {
		p := readProps(filepath.Join(a.dir(a.cur), "server.properties"))
		open = p["online-mode"] == "false" && p["white-list"] != "true"
	}
	st := H{"open": open, "servers": list, "state": a.state, "players": append([]string{}, a.players...), "notes": append([]string{}, a.notes...), "hint": a.hint, "knocks": append([]string{}, a.knocks...),
		"ram": totalRAM(), "pathWarn": pathWarn(a.data)}
	if a.cur != nil {
		st["cur"] = a.cur.ID
		st["uptime"] = int(time.Since(a.started).Seconds())
	}
	if since < a.logBase || since > a.logBase+len(a.log) {
		since = a.logBase
		st["reset"] = true
	}
	st["log"] = append([]string{}, a.log[since-a.logBase:]...)
	st["next"] = a.logBase + len(a.log)
	tun, gw, s := a.tun, a.gw, a.cur
	st["e4mc"] = a.e4mc
	a.mu.Unlock()
	if gw != nil {
		st["port"] = gw.port
		st["ips"] = localIPs()
	}
	if tun != nil {
		ad, e := tun.status()
		st["bore"], st["boreErr"] = ad, e
		if ad != "" && s != nil {
			st["page"] = "http://" + ad + "/" + s.Token
		}
	}
	a.task.mu.Lock()
	st["task"] = H{"active": a.task.Active, "title": a.task.Title, "pct": a.task.Pct, "error": a.task.Err}
	a.task.mu.Unlock()
	reply(w, st, nil)
}

func defaultRAM() int { return max(2048, min(6144, totalRAM()/3/512*512)) }

func (a *App) apiCreate(w http.ResponseWriter, r *http.Request) {
	var q struct {
		Name, MC, Loader, Admin string
		Eula, License           bool
	}
	err := body(r, &q)
	q.Name, q.Admin = strings.TrimSpace(q.Name), strings.TrimSpace(q.Admin)
	switch {
	case err != nil:
	case q.Name == "" || len([]rune(q.Name)) > 40:
		err = errors.New("дай серверу название до 40 букв")
	case !q.Eula:
		err = errors.New("без согласия с правилами Mojang сервер не запустится")
	case loaderName[q.Loader] == "" || !mcRe.MatchString(q.MC) || mcRe.FindString(q.MC) != q.MC:
		err = errors.New("выбери версию и загрузчик")
	case q.Admin != "" && !nickRe.MatchString(q.Admin):
		err = errors.New("в нике могут быть только латиница, цифры и _")
	}
	if err != nil {
		reply(w, nil, err)
		return
	}
	s := &Server{ID: time.Now().Format("060102-150405-") + randomToken(2), Name: q.Name, MC: q.MC, Loader: q.Loader, RAM: defaultRAM(),
		Token: randomToken(6), UseBore: true, UseE4mc: q.Loader != "vanilla" && cmpVer(q.MC, "1.18") >= 0, AutoBackup: true, AutoStart: true, Admin: q.Admin}
	if err = os.MkdirAll(filepath.Join(a.dir(s), "mods"), 0o755); err == nil {
		err = writeProps(filepath.Join(a.dir(s), "server.properties"), map[string]string{
			"motd": s.Name, "difficulty": "normal", "gamemode": "survival", "max-players": "8", "view-distance": "8", "simulation-distance": "6",
			"online-mode": strconv.FormatBool(q.License), "allow-flight": "true", "spawn-protection": "0", "pvp": "true", "white-list": "true", "enforce-whitelist": "true"})
	}
	if err == nil {
		err = a.save(s)
	}
	if err != nil {
		reply(w, nil, err)
		return
	}
	a.mu.Lock()
	a.servers[s.ID] = s
	a.mu.Unlock()
	drop := func() {
		a.mu.Lock()
		delete(a.servers, s.ID)
		a.mu.Unlock()
		os.RemoveAll(a.dir(s))
	}
	err = a.job("Готовлю сервер", func(t *Task) error {
		err := a.install(s, t)
		if err != nil {
			drop() // полусобранный сервер в списке только путает
		}
		return err
	})
	if err != nil {
		drop()
	}
	reply(w, H{"id": s.ID}, err)
}

func (a *App) apiPlayer(s *Server, r *http.Request) (any, error) {
	var q struct{ Name, Do string }
	if err := body(r, &q); err != nil {
		return nil, err
	}
	if !nickRe.MatchString(q.Name) {
		return nil, errors.New("в нике могут быть только латиница, цифры и _")
	}
	c := map[string]string{"op": "op", "deop": "deop", "kick": "kick", "ban": "ban", "pardon": "pardon", "white": "whitelist add", "unwhite": "whitelist remove", "ignore": "-"}[q.Do]
	if c == "" {
		return nil, errors.New("неизвестное действие")
	}
	a.mu.Lock()
	var l []string
	for _, k := range a.knocks {
		if k != q.Name {
			l = append(l, k)
		}
	}
	a.knocks = l
	a.mu.Unlock()
	if q.Do == "ignore" {
		return nil, nil
	}
	return nil, a.command(c + " " + q.Name)
}

var editable = []string{"motd", "difficulty", "gamemode", "hardcore", "max-players", "view-distance", "simulation-distance", "online-mode", "white-list",
	"pvp", "allow-flight", "spawn-protection", "level-seed", "enable-command-block"}

func (a *App) apiSettings(s *Server, r *http.Request) (any, error) {
	var q struct {
		Props                        map[string]string
		Name, Admin                  string
		RAM                          int
		UseBore, UseE4mc, AutoBackup bool
		AutoStart                    bool
	}
	if err := body(r, &q); err != nil {
		return nil, err
	}
	if err := a.idle(s); err != nil {
		return nil, err
	}
	q.Name, q.Admin = strings.TrimSpace(q.Name), strings.TrimSpace(q.Admin)
	if q.Name == "" || len([]rune(q.Name)) > 40 {
		return nil, errors.New("дай серверу название до 40 букв")
	}
	if q.Admin != "" && !nickRe.MatchString(q.Admin) {
		return nil, errors.New("в нике могут быть только латиница, цифры и _")
	}
	if q.RAM < 1024 || q.RAM > totalRAM() {
		return nil, fmt.Errorf("памяти можно дать от 1024 до %d МБ", totalRAM())
	}
	set := map[string]string{}
	for _, k := range editable {
		if v, ok := q.Props[k]; ok {
			set[k] = v
		}
	}
	if err := writeProps(filepath.Join(a.dir(s), "server.properties"), set); err != nil {
		return nil, err
	}
	a.mu.Lock()
	s.Name, s.Admin, s.RAM, s.UseBore, s.UseE4mc, s.AutoBackup, s.AutoStart = q.Name, q.Admin, q.RAM, q.UseBore, q.UseE4mc, q.AutoBackup, q.AutoStart
	a.mu.Unlock()
	return nil, a.save(s)
}

// ---- Страница друга ----

func (a *App) addresses(s *Server) [][2]string {
	a.mu.Lock()
	tun, e4 := a.tun, a.e4mc
	on := a.cur == s
	a.mu.Unlock()
	var out [][2]string
	if !on {
		return out
	}
	if e4 != "" {
		out = append(out, [2]string{s.Name + " (быстрый)", e4})
	}
	if tun != nil {
		if ad, _ := tun.status(); ad != "" {
			out = append(out, [2]string{s.Name, ad})
		}
	}
	return out
}

func (a *App) servePack(w http.ResponseWriter, s *Server, kind string) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	switch kind {
	case "mods.zip":
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", `attachment; filename="mods.zip"`)
		a.packZip(s, w)
	case "pack.mrpack":
		w.Header().Set("Content-Type", "application/x-modrinth-modpack+zip")
		w.Header().Set("Content-Disposition", `attachment; filename="server.mrpack"`)
		a.packMR(s, w, a.addresses(s))
	default:
		w.WriteHeader(404)
	}
}

var friendTpl = template.Must(template.ParseFS(webFS, "web/friend.html"))

func (a *App) friendHandler(s *Server) http.Handler {
	slots := make(chan struct{}, 4) // не больше четырёх скачиваний сразу, чтобы не душить игру
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if p[0] != s.Token || len(p) > 2 {
			http.Error(w, "Здесь только сервер Minecraft. Попроси у друга полную ссылку.", 404)
			return
		}
		if len(p) == 2 {
			if has([]string{"golos-c.woff2", "golos-l.woff2", "kelly-c.woff2", "kelly-l.woff2"}, p[1]) {
				http.ServeFileFS(w, r, webFS, "web/fonts/"+p[1])
				return
			}
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
				a.servePack(w, s, p[1])
			case <-time.After(20 * time.Second):
				http.Error(w, "Сейчас качают другие, попробуй через минуту.", 503)
			}
			return
		}
		mods := a.friendMods(s)
		var size int64
		for _, m := range mods {
			size += m.Size
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		friendTpl.Execute(w, H{"S": s, "Loader": loaderName[s.Loader], "Addrs": a.addresses(s), "Mods": mods, "MB": fmt.Sprintf("%.1f", float64(size)/(1<<20)), "Host": r.Host,
			"Forge": "https://maven.minecraftforge.net/net/minecraftforge/forge/" + s.MC + "-" + s.LoaderVer + "/forge-" + s.MC + "-" + s.LoaderVer + "-installer.jar",
			"Neo":   "https://maven.neoforged.net/releases/net/neoforged/neoforge/" + s.LoaderVer + "/neoforge-" + s.LoaderVer + "-installer.jar"})
	})
}
