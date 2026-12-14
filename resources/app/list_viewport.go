package app

import "github.com/onix-engine/onix/module"

type listViewport struct {
	y      float32
	offset float32
	height float32
	width  float32
}

func readListViewport(content *module.Content, id string) (listViewport, bool) {
	pane, ok := content.HTMLNode(content.Root(), id)
	if !ok {
		return listViewport{}, false
	}
	box, ok := pane.Bounds()
	if !ok || box.Height <= 0 {
		return listViewport{}, false
	}
	view := listViewport{y: box.Y, height: box.Height, width: box.Width}
	if area, ok := pane.ScrollContainer(); ok {
		offset, _ := content.ScrollOffset(area)
		view.offset = max(0, offset.Y())
	}
	return view, true
}
