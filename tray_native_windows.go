//go:build cgo && !onix_drm

package main

/*
#cgo LDFLAGS: -luxtheme
#include <windows.h>
#include <uxtheme.h>
#include <vssym32.h>
#include <stdint.h>

// Onix v0.26.2 systray/native.h. Keep the shell icon and message loop in
// Onix, but supply an HMENU with MIIM_BITMAP, unavailable on systray.Item.
typedef struct OnixTray OnixTray;
OnixTray *onix_tray_open(const char *, const uint8_t *, int, int, int);
void onix_tray_close(OnixTray *);
void onix_tray_wake(OnixTray *);
int onix_tray_next(OnixTray *, int);
void onix_tray_menu(OnixTray *, void *);

static BOOL themedPopup(void) {
	HTHEME theme = OpenThemeData(NULL, L"MENU");
	if (!theme) return FALSE;
	BOOL themed = IsThemePartDefined(theme, MENU_POPUPITEM, MPI_HOT);
	CloseThemeData(theme);
	return themed;
}

static HBITMAP menuBitmap(const uint8_t *rgba, int width, int height, BOOL themed) {
	BITMAPINFO info = {0};
	info.bmiHeader.biSize = sizeof(BITMAPINFOHEADER);
	info.bmiHeader.biWidth = width;
	info.bmiHeader.biHeight = -height;
	info.bmiHeader.biPlanes = 1;
	info.bmiHeader.biBitCount = 32;
	void *bits;
	HBITMAP bmp = CreateDIBSection(NULL, &info, DIB_RGB_COLORS, &bits, NULL, 0);
	if (bmp) {
		// Classic menus copy RGB without alpha. Themed menus composite
		// premultiplied BGRA against the actual menu/selection background.
		COLORREF bg = GetSysColor(COLOR_MENU);
		uint8_t *dst = bits;
		for (int i = 0; i < width * height * 4; i += 4) {
			int fill = themed ? 0 : 255 - rgba[i+3];
			dst[i] = rgba[i+2] + fill * GetBValue(bg) / 255;
			dst[i+1] = rgba[i+1] + fill * GetGValue(bg) / 255;
			dst[i+2] = rgba[i] + fill * GetRValue(bg) / 255;
			dst[i+3] = rgba[i+3] + fill;
		}
	}
	return bmp;
}

static BOOL appendItem(HMENU menu, UINT id, WCHAR *text, HMENU child, UINT state, HBITMAP bitmap) {
	if (!text) return AppendMenuW(menu, MF_SEPARATOR, 0, NULL);
	MENUITEMINFOW item = { .cbSize = sizeof(item),
		.fMask = MIIM_ID | MIIM_STATE | MIIM_STRING | MIIM_SUBMENU,
		.wID = id, .fState = state, .dwTypeData = text, .hSubMenu = child };
	if (bitmap) {
		item.fMask |= MIIM_BITMAP;
		item.hbmpItem = bitmap;
	}
	return InsertMenuItemW(menu, (UINT)-1, TRUE, &item);
}

// When only the speed counter is active, there is no window polling events.
static void pollTrayMessages(void) {
	MSG msg;
	if (PeekMessageW(&msg, NULL, 0, 0, PM_REMOVE)) {
		TranslateMessage(&msg);
		DispatchMessageW(&msg);
	}
}
*/
import "C"

import (
	"errors"
	"image"
	"image/draw"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"

	"gclash/internal/emoji"

	"github.com/onix-engine/onix/systray"
	"golang.org/x/sys/windows"
)

type desktopTray struct {
	systray.Tray
	mu        sync.Mutex // Quit may race Close.
	handle    *C.OnixTray
	quit      atomic.Bool
	hadWindow bool
	menu      nativeMenu
}

func (t *desktopTray) Open() error {
	if t.handle != nil {
		return errors.New("systray: already open")
	}
	t.quit.Store(false)
	title := C.CString(t.Title)
	defer C.free(unsafe.Pointer(title))
	var pixels *C.uint8_t
	var w, h int
	if t.Icon != nil {
		r := t.Icon.Bounds()
		w, h = r.Dx(), r.Dy()
		icon := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(icon, icon.Bounds(), t.Icon, r.Min, draw.Src)
		pixels = (*C.uint8_t)(unsafe.Pointer(&icon.Pix[0]))
	}
	runtime.LockOSThread()
	t.handle = C.onix_tray_open(title, pixels, C.int(w), C.int(h), 0)
	if t.handle == nil {
		runtime.UnlockOSThread()
		return systray.ErrUnavailable
	}
	if err := t.SetMenu(t.Menu); err != nil {
		t.Close()
		return err
	}
	return nil
}

func (t *desktopTray) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.handle != nil {
		C.onix_tray_close(t.handle)
		t.handle = nil
		t.menu.release()
		runtime.UnlockOSThread()
	}
}

func (t *desktopTray) Quit() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.handle != nil && !t.quit.Swap(true) {
		C.onix_tray_wake(t.handle)
	}
}

func (t *desktopTray) Dispatch(window interface{ Wake() }) bool {
	if t.quit.Load() || t.handle == nil {
		return false
	}
	var wait C.int
	if window == nil {
		if t.hadWindow {
			t.hadWindow = false
			if !t.KeepAliveOnWindowClose {
				return false
			}
			if t.OnTrayOnly != nil {
				t.OnTrayOnly()
				return !t.quit.Load()
			}
		}
		wait = 1
	} else if _, idle := window.(idleWake); idle {
		C.pollTrayMessages()
	} else {
		t.hadWindow = true
	}
	id := int(C.onix_tray_next(t.handle, wait))
	if i := id - t.menu.first; i >= 0 && i < len(t.menu.actions) {
		if action := t.menu.actions[i]; action != nil {
			action()
		}
	}
	return id >= 0 && !t.quit.Load()
}

type nativeMenu struct {
	themed  C.BOOL
	root    C.HMENU
	first   int
	actions []func()
	icons   emoji.MenuIcons
	bitmaps map[[4]*image.RGBA]C.HBITMAP
}

func (m *nativeMenu) release() {
	// DestroyMenu does not own the menu item bitmaps.
	for _, bitmap := range m.bitmaps {
		C.DeleteObject(C.HGDIOBJ(bitmap))
	}
	*m = nativeMenu{}
}

// Construct the replacement before retiring the old menu. Give commands
// fresh IDs so a pending click cannot select a different node after a refresh.
func (old *nativeMenu) next(items []systray.Item) (nativeMenu, error) {
	size, _ := (trayIconSize{}).SVGIconSize()
	m := nativeMenu{
		first:   max(1, old.first+len(old.actions)),
		themed:  C.themedPopup(),
		icons:   old.icons.Next(size),
		bitmaps: make(map[[4]*image.RGBA]C.HBITMAP),
	}
	m.root = m.build(items, false)
	// Keep only small rasterized glyphs between transfer-rate updates.
	m.icons.Close()
	if m.root == nil {
		m.release()
		return m, errors.New("systray: failed to create Windows menu")
	}
	return m, nil
}

func (t *desktopTray) SetMenu(items []systray.Item) error {
	if t.handle != nil {
		m, err := t.menu.next(items)
		if err != nil {
			return err
		}
		// Onix owns the HMENU from here and destroys its predecessor.
		C.onix_tray_menu(t.handle, unsafe.Pointer(m.root))
		t.menu.release()
		t.menu = m
	}
	t.Menu = items
	return nil
}

func (m *nativeMenu) label(value string) (string, C.HBITMAP) {
	text, glyphs := m.icons.Label(value)
	if glyphs[0] == nil {
		return value, nil
	}
	if bmp := m.bitmaps[glyphs]; bmp != nil {
		return text, bmp
	}
	if len(m.bitmaps) >= 512 {
		return value, nil
	}
	n := 1
	for n < len(glyphs) && glyphs[n] != nil {
		n++
	}
	size := glyphs[0].Rect.Dx()
	icon := image.NewRGBA(image.Rect(0, 0, n*size+size/4, size))
	for i, g := range glyphs[:n] {
		draw.Draw(icon, g.Bounds().Add(image.Pt(i*size, 0)), g, image.Point{}, draw.Src)
	}
	bmp := C.menuBitmap((*C.uint8_t)(unsafe.Pointer(&icon.Pix[0])), C.int(icon.Rect.Dx()), C.int(icon.Rect.Dy()), m.themed)
	if bmp == nil {
		return value, nil
	}
	m.bitmaps[glyphs] = bmp
	return text, bmp
}

func (m *nativeMenu) build(items []systray.Item, disabled bool) C.HMENU {
	menu := C.CreatePopupMenu()
	if menu == nil {
		return nil
	}
	for _, item := range items {
		var text *C.WCHAR
		var child C.HMENU
		var bitmap C.HBITMAP
		var state C.UINT
		var action func()
		if !item.Separator {
			off := disabled || item.Disabled
			if off {
				state |= C.MFS_DISABLED
			}
			if item.Checked {
				state |= C.MFS_CHECKED
			}
			if len(item.Submenu) != 0 {
				child = m.build(item.Submenu, off)
				if child == nil {
					C.DestroyMenu(menu)
					return nil
				}
			} else if !off {
				action = item.Action
			}
			label, _, _ := strings.Cut(item.Label, "\x00")
			label, bitmap = m.label(label)
			ptr, _ := windows.UTF16PtrFromString(strings.ReplaceAll(label, "&", "&&"))
			text = (*C.WCHAR)(unsafe.Pointer(ptr))
		}
		id := m.first + len(m.actions)
		m.actions = append(m.actions, action)
		if C.appendItem(menu, C.UINT(id), text, child, state, bitmap) == 0 {
			if child != nil {
				C.DestroyMenu(child)
			}
			C.DestroyMenu(menu)
			return nil
		}
	}
	return menu
}
