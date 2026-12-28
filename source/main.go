package main

import (
	"embed"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

//go:embed web
var webFS embed.FS

const panelPort = 8791

func main() {
	setupConsole()
	fmt.Print("\n  ПЕЧКА — домашний сервер Minecraft\n\n")
	exe, _ := os.Executable()
	data := filepath.Join(filepath.Dir(exe), "pechka-data")
	if d := os.Getenv("PECHKA_DATA"); d != "" {
		data = d
	}
	addr := fmt.Sprintf("127.0.0.1:%d", panelPort)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		c := &http.Client{Timeout: 2 * time.Second}
		if r, e := c.Get("http://" + addr + "/api/ping"); e == nil {
			b, _ := io.ReadAll(io.LimitReader(r.Body, 64))
			r.Body.Close()
			if string(b) == "pechka" {
				fmt.Println("  Печка уже запущена, открываю её панель.")
				openURL("http://" + addr)
				return
			}
		}
		fail("Порт " + fmt.Sprint(panelPort) + " занят другой программой: " + err.Error())
	}
	if err := os.MkdirAll(filepath.Join(data, "servers"), 0o755); err != nil {
		fail("Не могу писать в папку " + data + ". Перенеси программу, например, в C:\\Pechka")
	}
	a := &App{data: data, servers: map[string]*Server{}}
	a.load()

	go http.Serve(ln, a.panel())
	go a.hourly()
	fmt.Printf("  Панель:  http://%s\n  Файлы:   %s\n\n  Не закрывай это окно, пока играете.\n  Чтобы выйти, нажми «Выключить Печку» в панели.\n\n", addr, data)
	openURL("http://" + addr)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	select {
	case <-sig:
	case <-quit:
	}
	fmt.Println("  Останавливаю сервер и сохраняю мир…")
	a.stopAndWait(2 * time.Minute)
	time.Sleep(300 * time.Millisecond)
}

var quit = make(chan struct{}, 1)

func fail(s string) {
	fmt.Println("  " + s + "\n\n  Нажми Enter, чтобы закрыть.")
	fmt.Scanln()
	os.Exit(1)
}

// pathWarn предупреждает о папках, из которых серверы часто не запускаются.
func pathWarn(p string) string {
	l := strings.ToLower(p)
	if strings.Contains(l, `\temp\`) || strings.Contains(l, `\inetcache\`) {
		return `Программа запущена прямо из архива, и миры могут пропасть. Распакуй её, например, в C:\Pechka.`
	}
	for _, r := range p {
		if r > 126 || r == '!' {
			return `В пути к папке есть русские буквы или «!». Forge из-за этого может не запуститься. Надёжнее перенести программу в C:\Pechka.`
		}
	}
	return ""
}
