package ast

import (
	"fmt"
	"strconv"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

func ValidateExpression(expr string) error {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" {
		return fmt.Errorf("expression is empty")
	}
	src := "var __v = (" + trimmed + ");"
	t, err := Parse(Javascript, []byte(src))
	if err != nil {
		return err
	}
	defer t.Close()
	root := t.RootNode()
	if root.HasError() || root.NamedChildCount() != 1 {
		return fmt.Errorf("invalid JavaScript expression: %s", trimmed)
	}
	decl := root.NamedChild(0)
	if decl == nil || decl.Kind() != "variable_declaration" || decl.NamedChildCount() != 1 {
		return fmt.Errorf("invalid JavaScript expression: %s", trimmed)
	}
	declarator := decl.NamedChild(0)
	if declarator == nil || declarator.Kind() != "variable_declarator" {
		return fmt.Errorf("invalid JavaScript expression: %s", trimmed)
	}
	val := declarator.ChildByFieldName("value")
	if val == nil || val.Kind() != "parenthesized_expression" || val.HasError() {
		return fmt.Errorf("invalid JavaScript expression: %s", trimmed)
	}
	return nil
}

type TargetExpr struct {
	Owner string
	Prop  string
}

func ParseTargetExpression(expr string) (TargetExpr, error) {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" {
		return TargetExpr{}, fmt.Errorf("target expression is empty")
	}
	src := "(" + trimmed + ")"
	t, err := Parse(Javascript, []byte(src))
	if err != nil {
		return TargetExpr{}, err
	}
	defer t.Close()
	root := t.RootNode()
	if root.HasError() || root.NamedChildCount() != 1 {
		return TargetExpr{}, fmt.Errorf("invalid wrap target %q: expected an identifier or property path (e.g. fetch, Element.prototype.innerHTML)", trimmed)
	}
	stmt := root.NamedChild(0)
	if stmt == nil || stmt.Kind() != "expression_statement" || stmt.NamedChildCount() != 1 {
		return TargetExpr{}, fmt.Errorf("invalid wrap target %q: expected an identifier or property path", trimmed)
	}
	paren := stmt.NamedChild(0)
	if paren == nil || paren.Kind() != "parenthesized_expression" || paren.NamedChildCount() != 1 {
		return TargetExpr{}, fmt.Errorf("invalid wrap target %q: expected an identifier or property path", trimmed)
	}
	node := paren.NamedChild(0)
	return extractTarget(node, []byte(src), trimmed)
}

func extractTarget(node *sitter.Node, src []byte, raw string) (TargetExpr, error) {
	if node == nil || node.HasError() {
		return TargetExpr{}, fmt.Errorf("invalid wrap target %q", raw)
	}
	switch node.Kind() {
	case "identifier":
		return TargetExpr{Owner: "", Prop: nodeText(node, src)}, nil
	case "member_expression":
		obj := node.ChildByFieldName("object")
		prop := node.ChildByFieldName("property")
		if obj == nil || prop == nil || !validOwnerChain(obj) {
			return TargetExpr{}, fmt.Errorf("invalid wrap target %q: expected an identifier or property path", raw)
		}
		return TargetExpr{Owner: nodeText(obj, src), Prop: nodeText(prop, src)}, nil
	case "subscript_expression":
		obj := node.ChildByFieldName("object")
		idx := node.ChildByFieldName("index")
		if obj == nil || idx == nil || !validOwnerChain(obj) {
			return TargetExpr{}, fmt.Errorf("invalid wrap target %q: expected an identifier or property path", raw)
		}
		prop, ok := literalPropName(idx, src)
		if !ok {
			return TargetExpr{}, fmt.Errorf("invalid wrap target %q: subscript property must be a string literal", raw)
		}
		return TargetExpr{Owner: nodeText(obj, src), Prop: prop}, nil
	default:
		return TargetExpr{}, fmt.Errorf("invalid wrap target %q: expected an identifier or property path (e.g. fetch, Element.prototype.innerHTML)", raw)
	}
}

func validOwnerChain(node *sitter.Node) bool {
	if node == nil || node.HasError() {
		return false
	}
	switch node.Kind() {
	case "identifier", "this":
		return true
	case "member_expression":
		return validOwnerChain(node.ChildByFieldName("object"))
	case "subscript_expression":
		return validOwnerChain(node.ChildByFieldName("object"))
	default:
		return false
	}
}

func literalPropName(node *sitter.Node, src []byte) (string, bool) {
	if node.Kind() != "string" {
		return "", false
	}
	raw := nodeText(node, src)
	if len(raw) < 2 {
		return "", false
	}
	if raw[0] == '\'' && raw[len(raw)-1] == '\'' {
		inner := raw[1 : len(raw)-1]
		inner = strings.ReplaceAll(inner, `\'`, `'`)
		inner = strings.ReplaceAll(inner, `"`, `\"`)
		unq, err := strconv.Unquote(`"` + inner + `"`)
		if err != nil {
			return "", false
		}
		return unq, true
	}
	unq, err := strconv.Unquote(raw)
	if err != nil {
		return "", false
	}
	return unq, true
}

func nodeText(n *sitter.Node, src []byte) string {
	return string(src[n.StartByte():n.EndByte()])
}
