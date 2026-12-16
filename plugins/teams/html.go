package main

import (
	"strings"

	"golang.org/x/net/html"
)

// htmlText turns a message body in HTML (how Teams keeps most messages)
// into plain text: block elements and <br> become line breaks, an image
// becomes "(an image)", a mention keeps its name, and scripts and styles
// are dropped, and so is anything marked hidden (the hidden attribute, or a
// style such as display:none), which Teams would not show the owner but an
// AI would otherwise read. Nothing in it is followed or fetched.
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
			if hidden(n) {
				return
			}
			switch n.Data {
			case "script", "style", "head", "title", "template", "noscript":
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

// hiddenStyles are style declarations that keep an element's text from
// being seen, with spaces removed and lower case.
var hiddenStyles = []string{
	"display:none", "visibility:hidden", "visibility:collapse", "font-size:0", "opacity:0",
}

// hidden reports whether an element is marked so its text is not shown.
func hidden(n *html.Node) bool {
	for _, a := range n.Attr {
		switch strings.ToLower(a.Key) {
		case "hidden":
			return true
		case "style":
			st := strings.ToLower(strings.Join(strings.Fields(a.Val), ""))
			for _, d := range strings.Split(st, ";") {
				d = strings.TrimSuffix(d, "!important")
				for _, h := range hiddenStyles {
					if d == h || strings.HasPrefix(d, h) && isZeroUnit(d[len(h):]) {
						return true
					}
				}
			}
		}
	}
	return false
}

// isZeroUnit reports whether rest, after a "0" in a style, keeps it zero:
// nothing, a unit ("px", "em", "%"), or more zero digits (".0").
func isZeroUnit(rest string) bool {
	return strings.Trim(rest, ".0pxemrtc%") == ""
}
