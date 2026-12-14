package main

import (
	"strings"

	"golang.org/x/net/html"
)

// htmlText turns a message body in HTML (how Teams keeps most messages)
// into plain text: block elements and <br> become line breaks, an image
// becomes "(an image)", a mention keeps its name, and scripts and styles
// are dropped. Nothing in it is followed or fetched.
func htmlText(s string) string {
	if !strings.ContainsAny(s, "<&") {
		return s
	}
	doc, err := html.Parse(strings.NewReader(s))
	if err != nil {
		return s
	}
	var b strings.Builder
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
			return
		}
		if n.Type == html.ElementNode {
			switch n.Data {
			case "script", "style", "head", "title":
				return
			case "br":
				b.WriteString("\n")
				return
			case "img":
				b.WriteString(" (an image) ")
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if n.Type == html.ElementNode {
			switch n.Data {
			case "p", "div", "li", "tr", "h1", "h2", "h3", "h4", "h5", "h6", "blockquote":
				b.WriteString("\n")
			}
		}
	}
	walk(doc)
	return b.String()
}
