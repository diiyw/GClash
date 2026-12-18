package app

import (
	"errors"
	"strings"

	"gclash/internal/emoji"
	"github.com/onix-engine/onix/html/parse"
	"github.com/onix-engine/onix/module"
	"github.com/onix-engine/onix/scene/node"
	htmlui "github.com/onix-engine/onix/ui/html"
)

// Prepare both packaged documents and the HTML source used in development.
func prepareEmojiLabels(surface *htmlui.Surface) error {
	if surface.Document == nil {
		if compiledHTML {
			return errors.New("app: missing precompiled HTML document")
		}
		root, err := parse.ParseTree(surface.Value)
		if err != nil {
			return err
		}
		surface.Document = root
	}
	shapeLabelTree(surface.Document, nil)
	return nil
}

func shapeLabelTree(n *node.Node, optionText *strings.Builder) {
	if n.Type == node.TextNode {
		if optionText != nil {
			optionText.WriteString(n.Data)
		}
		n.Data = emoji.Display(n.Data)
		return
	}
	switch n.Data {
	case "textarea", "style", "script", "head":
		return
	case "option":
		// HTML derives an option's implicit value from its original text.
		if _, explicit := n.Attr("value"); !explicit {
			optionText = new(strings.Builder)
		}
	}
	for _, child := range n.Children {
		shapeLabelTree(child, optionText)
	}
	if n.Data == "option" && optionText != nil {
		n.SetAttr("value", strings.TrimSpace(optionText.String()))
	}
}

// Shape labels before HTML measures, wraps or ellipsizes them. Form values
// and semantic attributes (including option values and action IDs) stay raw.
type displayNode struct{ module.HTMLNode }

func (n displayNode) SetText(label string) bool {
	return n.HTMLNode.SetText(emoji.Display(label))
}

// The native textarea paints emoji over the original, copyable text.
func (n displayNode) SetTextareaText(value string) bool { return n.HTMLNode.SetText(value) }

func (n displayNode) FindByID(id string) (displayNode, bool) {
	node, ok := n.HTMLNode.FindByID(id)
	return displayNode{node}, ok
}

func (n displayNode) Clone() displayNode            { return displayNode{n.HTMLNode.Clone()} }
func (n displayNode) Append(child displayNode) bool { return n.HTMLNode.Append(child.HTMLNode) }
