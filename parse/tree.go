package parse

import (
	"context"
	"fmt"
	"iter"
	"slices"
	"strings"
)

// MaxDepth is the maximum number of command levels, excluding the root.
const MaxDepth = 64

// Node is a read-only view of a line of an indented hierarchy. Views may
// be copied or discarded without changing the tree. Pointer identity is
// not guaranteed across lookups. The root has no line and depth -1.
type Node struct{ data *treeNode }

// Keep references to the underlying tree private. Returning pointers to the
// actual nodes would let a caller overwrite one with *child = Node{}.
type treeNode struct {
	line     Line
	text     string
	indent   int
	depth    int
	parent   *treeNode
	children []*treeNode
}

// Line returns a copy of the original physical line.
func (n *Node) Line() Line { return n.data.line }

// Text returns the command without indentation or trailing spaces.
func (n *Node) Text() string { return n.data.text }

// Indent returns the indentation width, counting a tab as one.
func (n *Node) Indent() int { return n.data.indent }

// Depth returns the number of ancestors excluding the root, or -1 for the root.
func (n *Node) Depth() int { return n.data.depth }

// Parent returns the enclosing node, or nil for the root.
func (n *Node) Parent() *Node {
	if n.data.parent == nil {
		return nil
	}
	return &Node{n.data.parent}
}

// Children yields direct children in document order.
func (n *Node) Children() iter.Seq[*Node] {
	children := n.data.children
	return func(yield func(*Node) bool) {
		for _, child := range children {
			if !yield(&Node{child}) {
				return
			}
		}
	}
}

// ChildCount returns the number of direct children.
func (n *Node) ChildCount() int { return len(n.data.children) }

// ChildAt returns the zero-based child at i, or nil outside the range.
func (n *Node) ChildAt(i int) *Node {
	if i < 0 || i >= n.ChildCount() {
		return nil
	}
	return &Node{n.data.children[i]}
}

// String describes the position without revealing the command.
func (n *Node) String() string {
	if n == nil || n.data == nil {
		return "parse.Node{}"
	}
	return fmt.Sprintf("parse.Node{line: %d, depth: %d}", n.Line().Number, n.Depth())
}

// GoString omits the command as String does.
func (n *Node) GoString() string { return n.String() }

// TreeOptions tunes Tree. The zero value builds a plain indentation tree.
type TreeOptions struct {
	// Skip leaves a line out of the tree, such as a blank or a comment.
	Skip func(Line) bool
	// Reset leaves a line out and returns to the top level, such as the "#"
	// separators of Comware and VRP configurations.
	Reset func(Line) bool
}

// Tree builds a hierarchy from lines by indentation: a line becomes a
// child of the nearest previous line with a smaller indent, or of the root
// after a reset line. Nesting beyond MaxDepth returns a LimitError.
// Cancellation and errors never return a partial tree.
func Tree(ctx context.Context, lines iter.Seq[Line], o TreeOptions) (*Node, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root := &treeNode{depth: -1, indent: -1}
	stack := []*treeNode{root}
	for l := range lines {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if o.Reset != nil && o.Reset(l) {
			stack = stack[:1]
			continue
		}
		if o.Skip != nil && o.Skip(l) {
			continue
		}
		text := strings.TrimRight(l.Text, " \t")
		trimmed := strings.TrimLeft(text, " \t")
		indent := len(text) - len(trimmed)
		for len(stack) > 1 && stack[len(stack)-1].indent >= indent {
			stack = stack[:len(stack)-1]
		}
		if len(stack) > MaxDepth {
			return nil, &LimitError{Resource: "depth", Limit: MaxDepth, Observed: len(stack)}
		}
		parent := stack[len(stack)-1]
		n := &treeNode{line: l, text: trimmed, indent: indent, depth: parent.depth + 1, parent: parent}
		parent.children = append(parent.children, n)
		stack = append(stack, n)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &Node{root}, nil
}

// Path returns the texts from the top-level ancestor down to n.
func (n *Node) Path() []string {
	var out []string
	for p := n.data; p != nil && p.depth >= 0; p = p.parent {
		out = append(out, p.text)
	}
	slices.Reverse(out)
	return out
}

// Walk yields n's descendants depth first, in document order.
func (n *Node) Walk() iter.Seq[*Node] {
	root := n.data
	return func(yield func(*Node) bool) {
		var visit func(*treeNode) bool
		visit = func(p *treeNode) bool {
			for _, c := range p.children {
				if !yield(&Node{c}) || !visit(c) {
					return false
				}
			}
			return true
		}
		visit(root)
	}
}

// Child returns the first child whose text equals text.
func (n *Node) Child(text string) (*Node, bool) {
	for _, c := range n.data.children {
		if c.text == text {
			return &Node{c}, true
		}
	}
	return nil, false
}

// ChildrenWithPrefix returns the children whose text starts with prefix
// followed by a space or the end of the text.
func (n *Node) ChildrenWithPrefix(prefix string) []*Node {
	var out []*Node
	for _, c := range n.data.children {
		if rest, ok := strings.CutPrefix(c.text, prefix); ok && (rest == "" || rest[0] == ' ') {
			out = append(out, &Node{c})
		}
	}
	return out
}

// Find follows a path of exact texts from n.
func (n *Node) Find(path ...string) (*Node, bool) {
	cur := n
	for _, p := range path {
		next, ok := cur.Child(p)
		if !ok {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

// LastLine returns the number of the last line in n's subtree, or n's own
// line for a leaf. For the root of an empty tree it is 0.
func (n *Node) LastLine() int {
	last := n.Line().Number
	for c := range n.Walk() {
		last = max(last, c.Line().Number)
	}
	return last
}
