package main

import (
	"os/exec"
	"syscall"
	"unsafe"
)

func hideWindow(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
}

func openPath(p string) { exec.Command("explorer.exe", p).Start() }

func openURL(u string) { exec.Command("rundll32", "url.dll,FileProtocolHandler", u).Start() }

func totalRAM() int {
	var m struct {
		Length, Load                                                       uint32
		TotalPhys, AvailPhys, TotalPage, AvailPage, TotalV, AvailV, AvailX uint64
	}
	m.Length = uint32(unsafe.Sizeof(m))
	r, _, _ := syscall.NewLazyDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx").Call(uintptr(unsafe.Pointer(&m)))
	if r == 0 {
		return 8192
	}
	return int(m.TotalPhys >> 20)
}

func setupConsole() {
	k := syscall.NewLazyDLL("kernel32.dll")
	k.NewProc("SetConsoleOutputCP").Call(65001)
	t, _ := syscall.UTF16PtrFromString("Печка — не закрывай это окно, пока играете")
	k.NewProc("SetConsoleTitleW").Call(uintptr(unsafe.Pointer(t)))
}
