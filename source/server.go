package main

import (
	"archive/zip"
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

type Server struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	MC         string   `json:"mc"`
	Loader     string   `json:"loader"`
	LoaderVer  string   `json:"loaderVer"`
	RAM        int      `json:"ram"`
	Java       int      `json:"java"`
	Launch     []string `json:"launch"`
	Installed  bool     `json:"installed"`
	Token      string   `json:"token"`
	BorePort   int      `json:"borePort"`
	UseBore    bool     `json:"useBore"`
	UseE4mc    bool     `json:"useE4mc"`
	AutoBackup bool     `json:"autoBackup"`
	AutoStart  bool     `json:"autoRestart"` // поднимать сервер после падения
	ServerOnly []string `json:"serverOnly"`
	Admin      string   `json:"admin"`
}

type Task struct {
	mu     sync.Mutex
	Active bool
	Title  string
	Pct    int
	Err    string
}

func (t *Task) set(title string, pct int) {
	t.mu.Lock()
	t.Title, t.Pct = title, pct
	t.mu.Unlock()
}

func (t *Task) bytes(title string) func(int64, int64) {
	return func(d, n int64) {
		p := -1
		if n > 0 {
			p = int(d * 100 / n)
		}
		t.set(fmt.Sprintf("%s · %d МБ", title, d>>20), p)
	}
}

const (
	stOff = iota
	stStarting
	stOnline
	stStopping
)

type App struct {
	data string

	mu      sync.Mutex
	servers map[string]*Server
	state   int
	cur     *Server // запущенный
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	gw      *gateway
	tun     *tunnel
	e4mc    string
	players []string
	started time.Time
	log     []string
	logBase int
	notes   []string
	hint    string
	knocks  []string    // кого не пустил белый список
	asked   bool        // остановку попросили из игры
	crashes []time.Time // недавние падения
	exited  chan struct{}
	saved   chan struct{}
	jobMu   sync.Mutex // одна долгая работа за раз

	task Task
}

func (a *App) dir(s *Server) string { return filepath.Join(a.data, "servers", s.ID) }

var saveMu sync.Mutex

func (a *App) save(s *Server) error {
	saveMu.Lock()
	defer saveMu.Unlock()
	return writeJSONFile(filepath.Join(a.dir(s), "pechka.json"), s)
}

func (a *App) load() {
	m, _ := filepath.Glob(filepath.Join(a.data, "servers", "*", "pechka.json"))
	for _, p := range m {
		b, err := os.ReadFile(p)
		s := Server{AutoStart: true}
		if err == nil && json.Unmarshal(b, &s) == nil {
			s.ID = filepath.Base(filepath.Dir(p))
			a.servers[s.ID] = &s
		}
	}
}

func (a *App) logLine(l string) {
	a.mu.Lock()
	a.log = append(a.log, l)
	if n := len(a.log) - 3000; n > 0 {
		a.log = append([]string(nil), a.log[n:]...)
		a.logBase += n
	}
	a.mu.Unlock()
}

func (a *App) note(n string) {
	a.mu.Lock()
	a.notes = append(a.notes, n)
	if len(a.notes) > 5 {
		a.notes = a.notes[1:]
	}
	a.mu.Unlock()
}

// job выполняет долгую работу в фоне и показывает её ход в панели.
func (a *App) job(title string, f func(t *Task) error) error {
	if !a.jobMu.TryLock() {
		return errors.New("подожди, ещё не закончилось предыдущее дело")
	}
	a.task.mu.Lock()
	a.task.Active, a.task.Title, a.task.Pct, a.task.Err = true, title, -1, ""
	a.task.mu.Unlock()
	go func() {
		err := f(&a.task)
		a.task.mu.Lock()
		a.task.Active = false
		if err != nil {
			a.task.Err = err.Error()
		}
		a.task.mu.Unlock()
		a.jobMu.Unlock()
	}()
	return nil
}

func (a *App) running(s *Server) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state != stOff && a.cur == s
}

func (a *App) start(s *Server) error {
	a.mu.Lock()
	if a.state != stOff {
		a.mu.Unlock()
		return errors.New("сервер уже запущен")
	}
	a.state, a.cur, a.hint, a.players, a.notes, a.e4mc = stStarting, s, "", nil, nil, ""
	a.knocks, a.asked = nil, false
	a.logBase += len(a.log)
	a.log = nil
	a.mu.Unlock()
	err := a.job("Готовлю запуск", func(t *Task) error {
		err := a.launch(s, t)
		if err != nil {
			a.mu.Lock()
			a.state, a.cur = stOff, nil
			a.closeNet()
			a.mu.Unlock()
		}
		return err
	})
	if err != nil {
		a.mu.Lock()
		a.state, a.cur = stOff, nil
		a.mu.Unlock()
	}
	return err
}

func (a *App) closeNet() {
	if a.tun != nil {
		a.tun.stop()
		a.tun = nil
	}
	if a.gw != nil {
		a.gw.Close()
		a.gw = nil
	}
}

func (a *App) launch(s *Server, t *Task) error {
	if !s.Installed {
		if err := a.install(s, t); err != nil {
			return err
		}
	}
	java, err := a.ensureJava(s.Java, t)
	if err != nil {
		return err
	}
	t.set("Проверяю моды", -1)
	if err := a.ensureE4mc(s); err != nil {
		if errors.Is(err, errNoVersion) {
			a.note("Быстрого адреса e4mc нет для " + loaderName[s.Loader] + " " + s.MC + ". Остаётся постоянный адрес.")
		} else {
			a.note("Быстрый адрес e4mc не включился: " + err.Error())
		}
	}
	dir := a.dir(s)
	if s.AutoBackup && a.hasWorld(s) {
		t.set("Делаю копию мира на всякий случай", -1)
		if _, err := a.backup(s, "auto"); err != nil {
			a.note("Копия мира не сделалась: " + err.Error())
		}
		a.pruneBackups(s, 8)
	}
	internal := freePort()
	if err := writeProps(filepath.Join(dir, "server.properties"), map[string]string{
		"server-ip": "127.0.0.1", "server-port": fmt.Sprint(internal), "enable-query": "false", "enable-rcon": "false"}); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "eula.txt"), []byte("eula=true\n"), 0o644); err != nil {
		return err
	}
	gw, err := startGateway(25565, internal, a.friendHandler(s))
	if err != nil {
		return err
	}
	args := []string{fmt.Sprintf("-Xms%dM", min(1024, s.RAM)), fmt.Sprintf("-Xmx%dM", s.RAM),
		"-Dfile.encoding=UTF-8", "-Dstdout.encoding=UTF-8", "-Dstderr.encoding=UTF-8", "-Dsun.stdout.encoding=UTF-8",
		"-Dlog4j2.formatMsgNoLookups=true"}
	args = append(append(args, s.Launch...), "nogui")
	cmd := exec.Command(java, args...)
	cmd.Dir = dir
	hideWindow(cmd)
	in, err := cmd.StdinPipe()
	if err == nil {
		var out io.ReadCloser
		if out, err = cmd.StdoutPipe(); err == nil {
			cmd.Stderr = cmd.Stdout
			if err = cmd.Start(); err == nil {
				a.mu.Lock()
				a.cmd, a.stdin, a.gw, a.started, a.exited = cmd, in, gw, time.Now(), make(chan struct{})
				if s.UseBore {
					a.startBore(s)
				}
				a.mu.Unlock()
				go a.watch(s, cmd, out)
				return nil
			}
		}
	}
	gw.Close()
	return fmt.Errorf("Java не запустилась: %w", err)
}

// startBore вызывается под a.mu.
func (a *App) startBore(s *Server) {
	a.tun = startTunnel(fmt.Sprintf("127.0.0.1:%d", a.gw.port), s.BorePort, func(p int) {
		a.mu.Lock()
		s.BorePort = p
		a.mu.Unlock()
		a.save(s)
	})
}

var (
	ansiRe   = regexp.MustCompile("\x1b\\[[0-9;?]*[A-Za-z]")
	msgRe    = regexp.MustCompile(`^(?:\[[^\]]*\]\s*)+:?\s*(.*)$`)
	joinRe   = regexp.MustCompile(`^([\w.*\-]{1,32}) (?:\(formerly known as [^)]*\) )?joined the game$`)
	leftRe   = regexp.MustCompile(`^([\w.*\-]{1,32}) left the game$`)
	domainRe = regexp.MustCompile(`Domain assigned: ([\w.\-]+)`)
	doneRe   = regexp.MustCompile(`^Done \([\d.,]+\s*m?s\)!`)
)

var hints = []struct{ find, say string }{
	{"UnsupportedClassVersionError", "Мод или ядро собраны под другую Java. Скорее всего, мод не для этой версии Minecraft."},
	{"Incompatible mods found", "Моды не подошли друг другу или версии. Fabric пишет в консоли, какого мода или версии не хватает."},
	{"Incompatible mod set", "Моды не подошли друг другу или версии. В консоли написано, чего не хватает."},
	{"Missing or unsupported mandatory dependencies", "Какому-то моду не хватает другого мода. Название есть в консоли, найди его во вкладке «Моды»."},
	{"java.lang.OutOfMemoryError", "Серверу не хватило памяти. Добавь её в «Настройках»."},
	{"Could not reserve enough space", "На компьютере нет столько свободной памяти. Убавь её в «Настройках» или закрой лишнее."},
	{"insufficient memory for the Java Runtime", "На компьютере кончилась память. Убавь её в «Настройках» или закрой лишнее."},
	{"FAILED TO BIND TO PORT", "Порт занят другой программой. Попробуй запустить ещё раз."},
	{"session.lock", "Этот мир уже открыт. Закрой старый java.exe в диспетчере задач и запусти снова."},
	{"for invalid dist DEDICATED_SERVER", "Один из модов работает только у игрока. Найди его имя в консоли и поставь ему «Только у игроков»."},
	{"in environment type SERVER", "Один из модов работает только у игрока. Найди его имя в консоли и поставь ему «Только у игроков»."},
}

func (a *App) watch(s *Server, cmd *exec.Cmd, out io.Reader) {
	r := bufio.NewReaderSize(out, 64<<10)
	for {
		line, err := r.ReadString('\n')
		if line = strings.TrimRight(ansiRe.ReplaceAllString(line, ""), "\r\n"); line != "" {
			a.logLine(line)
			a.parse(s, line)
		}
		if err != nil {
			break
		}
	}
	err := cmd.Wait()
	a.mu.Lock()
	wasOnline := a.state == stOnline
	// После падения Minecraft иногда выходит с кодом 0, поэтому смотрим, просил ли кто-то остановку.
	crashed := a.state != stStopping && (err != nil || (wasOnline && !a.asked))
	if crashed && a.hint == "" {
		a.hint = "Сервер упал. Причина обычно видна в последних строках консоли."
	}
	if !crashed {
		a.hint = ""
	}
	a.state, a.cur, a.cmd, a.stdin, a.players, a.e4mc = stOff, nil, nil, nil, nil, ""
	a.closeNet()
	close(a.exited)
	again := false
	if crashed && wasOnline && s.AutoStart {
		var recent []time.Time
		for _, t := range a.crashes {
			if time.Since(t) < 15*time.Minute {
				recent = append(recent, t)
			}
		}
		a.crashes = append(recent, time.Now())
		again = len(a.crashes) <= 3
	}
	a.mu.Unlock()
	if crashed {
		a.logLine(fmt.Sprintf("— сервер упал (%v)", cmd.ProcessState))
		if again {
			a.logLine("— Печка поднимет его через 5 секунд")
			time.Sleep(5 * time.Second)
			if e := a.start(s); e == nil {
				a.note("Сервер упал в " + time.Now().Format("15:04") + " и поднят снова. Друзья могут заходить по постоянному адресу.")
			}
		} else if wasOnline && s.AutoStart {
			a.note("Сервер упал уже больше трёх раз за 15 минут, поэтому сам больше не запускается. Обычно виноват последний добавленный мод.")
		}
	} else {
		a.logLine("— сервер остановлен, мир сохранён")
	}
}

func (a *App) parse(s *Server, line string) {
	msg := line
	if m := msgRe.FindStringSubmatch(line); m != nil {
		msg = m[1]
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state == stStarting && doneRe.MatchString(msg) {
		a.state = stOnline
		if s.Admin != "" {
			fmt.Fprintf(a.stdin, "whitelist add %s\n", s.Admin)
		}
		// Без проверки лицензии ник можно подделать, поэтому права админа сами не выдаём.
		if s.Admin != "" && readProps(filepath.Join(a.dir(s), "server.properties"))["online-mode"] != "false" {
			fmt.Fprintf(a.stdin, "op %s\n", s.Admin)
		}
	}
	if m := joinRe.FindStringSubmatch(msg); m != nil && !has(a.players, m[1]) {
		a.players = append(a.players, m[1])
	}
	if m := leftRe.FindStringSubmatch(msg); m != nil {
		var l []string
		for _, p := range a.players {
			if p != m[1] {
				l = append(l, p)
			}
		}
		a.players = l
	}
	if strings.Contains(msg, "Stopping the server") && !strings.HasPrefix(msg, "<") {
		a.asked = true
	}
	if n := knockName(msg); n != "" && !has(a.knocks, n) && len(a.knocks) < 20 {
		a.knocks = append(a.knocks, n)
	}
	if m := domainRe.FindStringSubmatch(line); m != nil && strings.Contains(line, "e4mc") {
		a.e4mc = m[1]
	}
	if a.saved != nil && (strings.HasPrefix(msg, "Saved the game") || strings.HasPrefix(msg, "Saved the world")) {
		close(a.saved)
		a.saved = nil
	}
	if a.state == stStarting && a.hint == "" {
		for _, h := range hints {
			if strings.Contains(line, h.find) {
				a.hint = h.say
				break
			}
		}
	}
	if strings.Contains(line, "java.lang.OutOfMemoryError") {
		a.hint = hints[4].say
	}
}

var (
	knockProfile = regexp.MustCompile(`name=([\w.*\-]{1,32})[,\]]`)
	knockPlain   = regexp.MustCompile(`^(?:Disconnecting )?([\w.*\-]{1,32}) \(/`)
)

// knockName достаёт ник того, кого не пустил белый список.
func knockName(msg string) string {
	if strings.HasPrefix(msg, "<") || !(strings.Contains(msg, "not white-listed") || strings.Contains(msg, "not_whitelisted")) {
		return ""
	}
	if n := first(knockProfile, msg); n != "" {
		return n
	}
	return first(knockPlain, msg)
}

// hourly делает копию мира каждый час, пока кто-то играет.
func (a *App) hourly() {
	last := time.Now()
	for range time.Tick(time.Minute) {
		a.mu.Lock()
		s, on := a.cur, a.state == stOnline && len(a.players) > 0
		a.mu.Unlock()
		if !on || !s.AutoBackup || time.Since(last) < time.Hour {
			continue
		}
		if a.job("Делаю копию мира", func(t *Task) error {
			_, err := a.backup(s, "auto")
			a.pruneBackups(s, 8)
			return err
		}) == nil {
			last = time.Now()
		}
	}
}

func (a *App) command(c string) error {
	c = strings.TrimSpace(strings.NewReplacer("\n", " ", "\r", " ").Replace(strings.TrimPrefix(strings.TrimSpace(c), "/")))
	if c == "" {
		return nil
	}
	if c == "stop" {
		return a.stop()
	}
	a.mu.Lock()
	in := a.stdin
	a.mu.Unlock()
	if in == nil {
		return errors.New("сервер не запущен")
	}
	a.logLine("> " + c)
	_, err := io.WriteString(in, c+"\n")
	return err
}

func (a *App) stop() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stdin == nil {
		return errors.New("сервер не запущен")
	}
	if a.state == stStopping {
		return nil
	}
	a.state = stStopping
	io.WriteString(a.stdin, "stop\n")
	cmd, ex := a.cmd, a.exited
	go func() {
		select {
		case <-ex:
		case <-time.After(2 * time.Minute):
			a.logLine("— сервер не остановился за две минуты, закрываю принудительно")
			cmd.Process.Kill()
		}
	}()
	return nil
}

func (a *App) stopAndWait(d time.Duration) {
	a.mu.Lock()
	ex, on := a.exited, a.stdin != nil
	a.mu.Unlock()
	if !on {
		return
	}
	a.stop()
	select {
	case <-ex:
	case <-time.After(d):
	}
}

// ---- Мир и копии ----

func (a *App) worldName(s *Server) string {
	n := readProps(filepath.Join(a.dir(s), "server.properties"))["level-name"]
	if n == "" || !filepath.IsLocal(n) {
		return "world"
	}
	return n
}

func (a *App) hasWorld(s *Server) bool {
	return exists(filepath.Join(a.dir(s), a.worldName(s), "level.dat"))
}

type Backup struct {
	File string `json:"file"`
	Size int64  `json:"size"`
	Time int64  `json:"time"`
}

func (a *App) backups(s *Server) []Backup {
	out := []Backup{}
	es, _ := os.ReadDir(filepath.Join(a.dir(s), "backups"))
	for _, e := range es {
		if st, err := e.Info(); err == nil && strings.HasSuffix(e.Name(), ".zip") {
			out = append(out, Backup{e.Name(), st.Size(), st.ModTime().UnixMilli()})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time > out[j].Time })
	return out
}

func (a *App) pruneBackups(s *Server, keep int) {
	n := 0
	for _, b := range a.backups(s) {
		if strings.HasSuffix(b.File, "-auto.zip") {
			if n++; n > keep {
				os.Remove(filepath.Join(a.dir(s), "backups", b.File))
			}
		}
	}
}

func (a *App) backup(s *Server, tag string) (string, error) {
	if !a.hasWorld(s) {
		return "", errors.New("мира ещё нет, запусти сервер хотя бы раз")
	}
	a.mu.Lock()
	live := a.state == stOnline && a.cur == s
	var saved chan struct{}
	if live {
		saved = make(chan struct{})
		a.saved = saved
	}
	a.mu.Unlock()
	if live {
		a.command("save-off")
		defer a.command("save-on")
		if cmpVer(s.MC, "1.13") >= 0 {
			a.command("save-all flush")
		} else {
			a.command("save-all")
		}
		select {
		case <-saved:
		case <-time.After(45 * time.Second):
			return "", errors.New("сервер не успел сохранить мир, попробуй ещё раз")
		}
	}
	dir := filepath.Join(a.dir(s), "backups")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	name := time.Now().Format("2006-01-02_15-04-05") + "-" + tag + ".zip"
	tmp := filepath.Join(dir, name+".part")
	f, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	zw := zip.NewWriter(f)
	err = zipDir(zw, filepath.Join(a.dir(s), a.worldName(s)), "world")
	if e := zw.Close(); err == nil {
		err = e
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		os.Remove(tmp)
		return "", err
	}
	return name, os.Rename(tmp, filepath.Join(dir, name))
}

// importWorld ставит мир из архива. Прежний мир не удаляется, а откладывается в копии.
func (a *App) importWorld(s *Server, zipPath string) error {
	if a.running(s) {
		return errors.New("сначала останови сервер")
	}
	z, err := zip.OpenReader(zipPath)
	if err != nil {
		return errors.New("это не zip-архив")
	}
	prefix, found := "", false
	for _, f := range z.File {
		n := strings.ReplaceAll(f.Name, "\\", "/")
		if n == "level.dat" || strings.HasSuffix(n, "/level.dat") {
			if p := strings.TrimSuffix(n, "level.dat"); !found || len(p) < len(prefix) {
				prefix, found = p, true
			}
		}
	}
	z.Close()
	if !found {
		return errors.New("в архиве нет level.dat, значит это не мир Minecraft")
	}
	tmp := filepath.Join(a.dir(s), "world-new")
	os.RemoveAll(tmp)
	if err := unzip(zipPath, tmp, prefix, false); err != nil {
		os.RemoveAll(tmp)
		return err
	}
	if a.hasWorld(s) {
		if _, err := a.backup(s, "before"); err != nil {
			os.RemoveAll(tmp)
			return err
		}
	}
	w := filepath.Join(a.dir(s), a.worldName(s))
	if err := os.RemoveAll(w); err != nil {
		return err
	}
	return os.Rename(tmp, w)
}
