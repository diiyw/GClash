//go:build cgo && !onix_drm

package main

import (
	"runtime"
	"testing"
	"unsafe"

	"github.com/onix-engine/onix/systray"
	"golang.org/x/sys/windows"
)

func TestWindowsTrayEmoji(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var previous nativeMenu
	clicked := false
	items := []systray.Item{{Label: "🚀 Select", Submenu: []systray.Item{
		{Label: "🇭🇰 HK & Test   | 42ms", Checked: true, Action: func() { clicked = true }},
		{Label: "🇭🇰 HK", Disabled: true, Action: func() { t.Error("disabled action called") }},
		{Label: "🇯🇵👩🏽‍💻 Japan"},
		{Label: "Plain"},
	}}}
	// Build without registering an icon, so this also runs without Explorer.
	user := windows.NewLazySystemDLL("user32.dll")
	destroy := user.NewProc("DestroyMenu")
	first, err := previous.next(items)
	if err != nil {
		t.Fatal(err)
	}
	defer first.release()
	defer destroy.Call(uintptr(unsafe.Pointer(first.root)))
	m, err := first.next(items)
	if err != nil {
		t.Fatal(err)
	}
	defer m.release()
	defer destroy.Call(uintptr(unsafe.Pointer(m.root)))
	if m.first < first.first+len(first.actions) || len(m.bitmaps) != 3 {
		t.Fatal("menu refresh lost icons or reused stale command IDs")
	}
	// Inspect Win32's copy of the submenu, including the check and icon columns.
	child := user.NewProc("GetSubMenu")
	info := user.NewProc("GetMenuItemInfoW")
	handle, _, _ := child.Call(uintptr(unsafe.Pointer(m.root)), 0)
	if handle == 0 {
		t.Fatal("missing native submenu")
	}
	for i, want := range []struct {
		text  string
		state uint32
		icon  bool
	}{{"HK && Test   | 42ms", 8, true}, {"HK", 3, true}, {"Japan", 0, true}, {"Plain", 0, false}} {
		var buf [128]uint16
		var item struct {
			size, mask, kind, state, id       uint32
			submenu, checked, unchecked, data uintptr
			text                              *uint16
			length                            uint32
			bitmap                            uintptr
		}
		item.size = uint32(unsafe.Sizeof(item))
		item.mask = 0x01 | 0x02 | 0x40 | 0x80 // MIIM_STATE | ID | STRING | BITMAP
		item.text = &buf[0]
		item.length = uint32(len(buf))
		ok, _, err := info.Call(handle, uintptr(i), 1, uintptr(unsafe.Pointer(&item)))
		if ok == 0 {
			t.Fatal(err)
		}
		if got := windows.UTF16ToString(buf[:]); got != want.text || item.state != want.state || (item.bitmap != 0) != want.icon {
			t.Fatalf("item %d: text=%q state=%x bitmap=%x", i, got, item.state, item.bitmap)
		}
		action := m.actions[int(item.id)-m.first]
		if i == 0 {
			action()
		} else if action != nil {
			t.Fatal("unexpected menu action")
		}
	}
	if !clicked || items[0].Submenu[0].Label != "🇭🇰 HK & Test   | 42ms" {
		t.Fatal("native menu changed the action or the source label")
	}
}
