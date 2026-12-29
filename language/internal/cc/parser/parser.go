// Copyright 2026 EngFlow Inc. All rights reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package parser implements a lightweight scanner / parser that extracts high-level information from a C/C++ translation unit
// without requiring a full pre-processor or compiler front-end.  It recognises:
//
//   - `#include` lines (both angle-bracket and quoted form)
//   - Conditional compilation guards formed with `#if[*]`, `#ifdef`, `#ifndef` and friends, and converts the boolean logic into an ExprAST declared in the same package.
//   - The presence of a `main()` function – useful for distinguishing executables from libraries.
//
// The parser is not a complete C/C++ pre-processor – it only understands enough of the grammar to serve the purposes of gazelle_cc and deliberately ignores tokens that are irrelevant for dependency extraction.
package parser

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/EngFlow/gazelle_cc/internal/collections"
	"github.com/EngFlow/gazelle_cc/language/internal/cc/lexer"
)

func isRelevantTokenType(token lexer.Token) bool {
	switch token.Type {
	case lexer.TokenType_Whitespace, lexer.TokenType_ContinueLine, lexer.TokenType_CommentSingleLine, lexer.TokenType_CommentMultiLine:
		return false
	default:
		return true
	}
}

// ParseSource reads and parses C/C++ source, returning structured SourceInfo.
func ParseSource(input []byte) SourceInfo {
	allTokens := lexer.NewLexer(input).AllTokens()
	filteredTokens := collections.FilterSeq(allTokens, isRelevantTokenType)
	p := parser{tokensLeft: slices.Collect(filteredTokens)}
	p.sourceInfo.Directives = p.parseDirectivesUntil(func(tokenType lexer.TokenType) bool { return tokenType == lexer.TokenType_EOF })
	return p.sourceInfo
}

// ParseSourceFile opens filename and feeds its contents to the extractor.
func ParseSourceFile(filename string) (SourceInfo, error) {
	content, err := os.ReadFile(filename)
	if err != nil {
		return SourceInfo{}, err
	}
	return ParseSource(content), nil
}

type (
	parseRule struct {
		precedence   precedence
		prefixParser prefixParseFn
		infixParser  infixParserFn
	}
	prefixParseFn func(p *parser) (Expr, error)
	infixParserFn func(p *parser, lhs Expr) (Expr, error)
	precedence    int
)

const (
	precedenceLowest  precedence = iota
	precedenceOr                 // ||
	precedenceAnd                // &&
	precedenceCompare            // ==, !=, <, <=, >, >=
	precedenceBang               // ! (prefix)
	precedenceParens             // (
)

// exprKeywordsPrecedence maps operator tokens to their precedence and parser
// functions. This is initialized in init() to avoid cyclic reference errors at
// package init time.
var exprKeywordsPrecedence map[lexer.TokenType]parseRule

func init() {
	exprKeywordsPrecedence = map[lexer.TokenType]parseRule{
		lexer.TokenType_OperatorLogicalNot:     {precedence: precedenceBang, prefixParser: parseUnaryBangOperator},
		lexer.TokenType_ParenthesisLeft:        {precedence: precedenceParens, prefixParser: parseUnaryOpenParenthesis, infixParser: parseBinaryApplyOperator},
		lexer.TokenType_PreprocessorDefined:    {precedence: precedenceLowest, prefixParser: parseDefinedExpr},
		lexer.TokenType_OperatorLogicalOr:      {precedence: precedenceOr, infixParser: parseBinaryLogicOrOperator},
		lexer.TokenType_OperatorLogicalAnd:     {precedence: precedenceAnd, infixParser: parseBinaryLogicAndOperator},
		lexer.TokenType_OperatorEqual:          {precedence: precedenceCompare, infixParser: parseBinaryCompareOperator},
		lexer.TokenType_OperatorNotEqual:       {precedence: precedenceCompare, infixParser: parseBinaryCompareOperator},
		lexer.TokenType_OperatorGreater:        {precedence: precedenceCompare, infixParser: parseBinaryCompareOperator},
		lexer.TokenType_OperatorGreaterOrEqual: {precedence: precedenceCompare, infixParser: parseBinaryCompareOperator},
		lexer.TokenType_OperatorLess:           {precedence: precedenceCompare, infixParser: parseBinaryCompareOperator},
		lexer.TokenType_OperatorLessOrEqual:    {precedence: precedenceCompare, infixParser: parseBinaryCompareOperator},
	}
}

// parseExprPrecedence implements Pratt parsing for expressions, handling C
// preprocessor conditionals. minPrecedence controls operator binding
// (precedence climbing).
func (p *parser) parseExprPrecedence(minPrecedence precedence) (Expr, error) {
	var result Expr
	var err error
	rule, exists := exprKeywordsPrecedence[p.peekToken()]
	if exists && rule.prefixParser != nil {
		result, err = rule.prefixParser(p)
	} else {
		token := p.nextToken()
		result, err = parseValue(token)
		if err == nil && token.Type == lexer.TokenType_LiteralInteger {
			p.skipIntSuffix(token)
		}
	}

	if err != nil {
		return nil, err
	}

	for {
		rule, exists := exprKeywordsPrecedence[p.peekToken()]
		if !exists || rule.precedence < minPrecedence || rule.infixParser == nil {
			return result, nil // current operator binds less - stop and return
		}

		result, err = rule.infixParser(p, result)
		if err != nil {
			return nil, err
		}
	}
}

func parseBinaryLogicOrOperator(p *parser, lhs Expr) (Expr, error) {
	p.nextToken()
	rhs, err := p.parseExprPrecedence(precedenceOr + 1)
	if err != nil {
		return nil, err
	}
	return Or{L: lhs, R: rhs}, nil
}

func parseBinaryLogicAndOperator(p *parser, lhs Expr) (Expr, error) {
	p.nextToken()
	rhs, err := p.parseExprPrecedence(precedenceAnd + 1)
	if err != nil {
		return nil, err
	}
	return And{L: lhs, R: rhs}, nil
}

func parseBinaryCompareOperator(p *parser, lhs Expr) (Expr, error) {
	operator := p.nextToken().Type
	rhs, err := p.parseExprPrecedence(precedenceCompare + 1)
	if err != nil {
		return nil, err
	}
	return Compare{Left: lhs, Op: operator, Right: rhs}, nil
}

func parseBinaryApplyOperator(p *parser, lhs Expr) (Expr, error) {
	op := p.nextToken()
	ident, ok := lhs.(Ident)
	if !ok {
		return nil, fmt.Errorf("%s: expected identifier for apply operator, got %T", op.Location, lhs)
	}

	args := []Expr{}
	for {
		switch p.peekToken() {
		case lexer.TokenType_EOF, lexer.TokenType_Newline:
			return nil, fmt.Errorf("%s: unexpected %s while parsing apply operator %q", p.location(), p.peekToken(), ident)
		case lexer.TokenType_Comma:
			p.nextToken()
			continue
		case lexer.TokenType_ParenthesisRight:
			p.nextToken()
			return Apply{Name: ident, Args: args}, nil
		default:
			arg, err := p.parseExprPrecedence(precedenceLowest)
			if err != nil {
				return nil, err
			}
			args = append(args, arg)
		}
	}
}

func parseUnaryBangOperator(p *parser) (Expr, error) {
	p.nextToken()
	inner, err := p.parseExprPrecedence(precedenceBang + 1)
	if err != nil {
		return nil, err
	}
	return Not{X: inner}, nil
}

func parseUnaryOpenParenthesis(p *parser) (Expr, error) {
	p.nextToken()
	expr, err := p.parseExprPrecedence(precedenceLowest + 1)
	if err != nil {
		return nil, err
	}
	if _, err := p.expectNextToken(lexer.TokenType_ParenthesisRight); err != nil {
		return nil, err
	}
	return expr, nil
}

// parseIncludeDirective parses an #include or #include_next directive,
// extracting its path and kind (system/user).
func (p *parser) parseIncludeDirective() (Directive, error) {
	p.nextToken()
	switch p.peekToken() {
	// Handle #include <system_include.h>
	case lexer.TokenType_PreprocessorSystemPath:
		pathToken := p.nextToken()
		path := strings.TrimSuffix(strings.TrimPrefix(pathToken.Content, "<"), ">")
		return IncludeDirective{Path: path, IsSystem: true, LineNumber: pathToken.Location.Line}, nil
	// Handle #include "local_include.h"
	case lexer.TokenType_LiteralString:
		pathToken := p.nextToken()
		path := strings.Trim(pathToken.Content, `"`)
		return IncludeDirective{Path: path, IsSystem: false, LineNumber: pathToken.Location.Line}, nil
	default:
		return nil, fmt.Errorf("%s: expected %s or %s, got %s", p.location(), lexer.TokenType_PreprocessorSystemPath, lexer.TokenType_LiteralString, p.peekToken())
	}
}

// parseDefinedExpr parses the `defined` operator for macro checks in #if
// expressions.
func parseDefinedExpr(p *parser) (Expr, error) {
	p.nextToken()
	var name Ident
	var err error
	if p.peekToken() == lexer.TokenType_ParenthesisLeft {
		p.nextToken()
		name, err = p.parseIdent()
		if err != nil {
			return nil, err
		}
		if _, err := p.expectNextToken(lexer.TokenType_ParenthesisRight); err != nil {
			return nil, err
		}
	} else {
		name, err = p.parseIdent()
		if err != nil {
			return nil, err
		}
	}
	return Defined{Name: name}, nil
}

type parser struct {
	tokensLeft []lexer.Token // Tokens yet to be processed
	sourceInfo SourceInfo    // Accumulated parser state
}

// Drop n tokens from the front of the input stream.
func (p *parser) dropTokens(n int) {
	p.tokensLeft = p.tokensLeft[n:]
}

// Drop all newline tokens from the front of the input stream.
func (p *parser) dropNewlines() {
	for p.peekToken() == lexer.TokenType_Newline {
		p.nextToken()
	}
}

// Return the next token type without consuming it, or TokenType_EOF if no
// tokens are left.
func (p *parser) peekToken() lexer.TokenType {
	if len(p.tokensLeft) == 0 {
		return lexer.TokenType_EOF
	}
	return p.tokensLeft[0].Type
}

// Return the location of the next token to be read, or CursorEOF if no tokens
// are left.
func (p *parser) location() lexer.Cursor {
	if len(p.tokensLeft) == 0 {
		return lexer.CursorEOF
	}
	return p.tokensLeft[0].Location
}

// Return the next token and consume it, or TokenEmpty if no tokens are left.
func (p *parser) nextToken() lexer.Token {
	if len(p.tokensLeft) == 0 {
		return lexer.TokenEOF
	}

	token := p.tokensLeft[0]
	p.dropTokens(1)
	return token
}

// Return the next token and consume it if it matches expected type. Otherwise
// return an error, without consuming the token.
func (p *parser) expectNextToken(expected lexer.TokenType) (lexer.Token, error) {
	if p.peekToken() != expected {
		return lexer.TokenEOF, fmt.Errorf("%s: expected %s, got %s", p.location(), expected, p.peekToken())
	}
	return p.nextToken(), nil
}

// parseDirectivesUntil reads tokens and parses directives until shouldStop
// returns true. It handles main(), #include, and preprocessor blocks, and
// builds the nested directive structure.
func (p *parser) parseDirectivesUntil(shouldStop func(token lexer.TokenType) bool) []Directive {
	var directives []Directive
	for !shouldStop(p.peekToken()) {
		switch {
		case p.peekToken() == lexer.TokenType_EOF:
			// missing closing directive for IfBlock or ConditionalBranch; the
			// error will be handled by parseIfBlock
			return directives
		case p.peekToken() == lexer.TokenType_Identifier:
			if p.tryParseMainFunction() {
				p.sourceInfo.HasMain = true
			}
		case p.peekToken().IsPreprocessorDirective():
			directive, err := p.parseDirective()
			if err == nil {
				directives = append(directives, directive)
			} else {
				p.sourceInfo.Errors = append(p.sourceInfo.Errors, err)
			}
		default:
			p.nextToken()
		}
	}

	return directives
}

// parseExpr parses a preprocessor expression (#if/#elif condition) as an Expr
// AST.
func (p *parser) parseExpr() (Expr, error) {
	expr, err := p.parseExprPrecedence(precedenceLowest)

	exprEnd := p.location()
	exprTail := p.readUntilNewline()
	if err == nil && len(exprTail) > 0 {
		err = fmt.Errorf("%s: unexpected token(s) in expression: %s", exprEnd, strings.Join(exprTail, " "))
	}

	return expr, err
}

// readUntilNewline skips all tokens until the end of the line, returning all
// read tokens (excluding the newline) as a slice of strings.
func (p *parser) readUntilNewline() []string {
	newlineIndex := slices.IndexFunc(p.tokensLeft, func(token lexer.Token) bool { return token.Type == lexer.TokenType_Newline })
	dropIndex := newlineIndex + 1
	if newlineIndex < 0 {
		// no newline found, read until end of input
		newlineIndex = len(p.tokensLeft)
		dropIndex = len(p.tokensLeft)
	}

	result := collections.MapSlice(p.tokensLeft[:newlineIndex], func(token lexer.Token) string { return token.Content })
	p.dropTokens(dropIndex)
	return result
}

// parseIdent reads the next identifier token.
func (p *parser) parseIdent() (Ident, error) {
	token, err := p.expectNextToken(lexer.TokenType_Identifier)
	if err != nil {
		return "", err
	}
	return Ident(token.Content), nil
}

// isEndOfIfBranch checks if a token marks the end or transition of a #if block
// branch.
func isEndOfIfBranch(tokenType lexer.TokenType) bool {
	switch tokenType {
	case lexer.TokenType_PreprocessorElif, lexer.TokenType_PreprocessorElifdef, lexer.TokenType_PreprocessorElifndef, lexer.TokenType_PreprocessorElse, lexer.TokenType_PreprocessorEndif:
		return true
	default:
		return false
	}
}

// parseIfBranch parses a single #if/#ifdef/#ifndef/#elif/#elifdef/#elifndef
// branch and its body.
func (p *parser) parseIfBranch(kind BranchKind) (ConditionalBranch, error) {
	var cond Expr
	var err error

	switch directive := p.nextToken().Type; directive {
	case lexer.TokenType_PreprocessorIfdef, lexer.TokenType_PreprocessorElifdef:
		ident, err := p.parseIdent()
		if err != nil {
			return ConditionalBranch{}, err
		}
		cond = Defined{Name: ident}
	case lexer.TokenType_PreprocessorIfndef, lexer.TokenType_PreprocessorElifndef:
		ident, err := p.parseIdent()
		if err != nil {
			return ConditionalBranch{}, err
		}
		cond = Not{X: Defined{Name: ident}}
	case lexer.TokenType_PreprocessorIf, lexer.TokenType_PreprocessorElif:
		cond, err = p.parseExpr()
		if err != nil {
			return ConditionalBranch{}, err
		}
	default:
		return ConditionalBranch{}, fmt.Errorf("unsupported branch directive: %s", directive)
	}

	body := p.parseDirectivesUntil(isEndOfIfBranch)
	return ConditionalBranch{
		Kind:      kind,
		Condition: cond,
		Body:      body,
	}, nil
}

// Recover to a reasonable synchronization point after failing to parse an
// IfBlock.
func (p *parser) skipIfBlock() {
	for {
		switch p.nextToken().Type {
		case lexer.TokenType_PreprocessorEndif, lexer.TokenType_EOF:
			return
		}
	}
}

// parseIfBlock parses an entire #if/#ifdef/#ifndef block (including
// #elif/#else/#endif) and all nested directives.
func (p *parser) parseIfBlock() (IfBlock, error) {
	var branches []ConditionalBranch
	lastBranchType := p.peekToken()
	lastBranchLocation := p.location()

	firstBranch, err := p.parseIfBranch(IfBranch)
	if err != nil {
		return IfBlock{}, err
	}
	branches = append(branches, firstBranch)

	for {
		switch p.peekToken() {
		case lexer.TokenType_PreprocessorElif, lexer.TokenType_PreprocessorElifdef, lexer.TokenType_PreprocessorElifndef:
			lastBranchType = p.peekToken()
			lastBranchLocation = p.location()
			branch, err := p.parseIfBranch(ElifBranch)
			if err != nil {
				return IfBlock{}, err
			}
			branches = append(branches, branch)

		case lexer.TokenType_PreprocessorElse:
			lastBranchType = p.peekToken()
			lastBranchLocation = p.location()
			p.nextToken()
			body := p.parseDirectivesUntil(func(tokenType lexer.TokenType) bool { return tokenType == lexer.TokenType_PreprocessorEndif })
			branches = append(branches, ConditionalBranch{
				Kind:      ElseBranch,
				Condition: nil,
				Body:      body,
			})

		case lexer.TokenType_PreprocessorEndif:
			p.nextToken()
			return IfBlock{Branches: branches}, nil

		default:
			return IfBlock{}, fmt.Errorf("%s: missing %s for %s", lastBranchLocation, lexer.TokenType_PreprocessorEndif, lastBranchType)
		}
	}
}

// parseDefineDirective parses a #define directive, capturing the macro name and
// tokens.
func (p *parser) parseDefineDirective() (DefineDirective, error) {
	p.nextToken()
	ident, err := p.parseIdent()
	if err != nil {
		return DefineDirective{}, err
	}
	defineArgs := []string{}
	if p.peekToken() == lexer.TokenType_ParenthesisLeft {
		p.nextToken()
		// Function-like macro definition
	parseArgs:
		for {
			switch p.peekToken() {
			case lexer.TokenType_ParenthesisRight:
				// end of argument list
				p.nextToken()
				break parseArgs
			case lexer.TokenType_Comma:
				// skip commas
				p.nextToken()
				continue
			case lexer.TokenType_Identifier:
				// argument name
				defineArgs = append(defineArgs, p.nextToken().Content)
			default:
				return DefineDirective{}, fmt.Errorf("%s: unexpected %s while parsing macro argument list of %q", p.location(), p.peekToken(), ident)
			}
		}
	}
	return DefineDirective{Name: ident.String(), Args: defineArgs, Body: p.readUntilNewline()}, nil
}

// parseUndefineDirective parses a #undef directive and its macro name.
func (p *parser) parseUndefineDirective() (UndefineDirective, error) {
	p.nextToken()
	ident, err := p.parseIdent()
	if err != nil {
		return UndefineDirective{}, err
	}
	return UndefineDirective{Name: ident.String()}, nil
}

// parseDirective dispatches to the appropriate directive parser based on the
// token.
func (p *parser) parseDirective() (Directive, error) {
	switch p.peekToken() {
	case lexer.TokenType_PreprocessorInclude, lexer.TokenType_PreprocessorIncludeNext:
		return p.parseIncludeDirective()
	case lexer.TokenType_PreprocessorIf, lexer.TokenType_PreprocessorIfdef, lexer.TokenType_PreprocessorIfndef:
		ifBlock, err := p.parseIfBlock()
		if err != nil {
			p.skipIfBlock()
		}
		return ifBlock, err
	case lexer.TokenType_PreprocessorDefine:
		return p.parseDefineDirective()
	case lexer.TokenType_PreprocessorUndef:
		return p.parseUndefineDirective()
	default:
		token := p.nextToken()
		if isEndOfIfBranch(token.Type) {
			p.skipIfBlock()
			return nil, fmt.Errorf("%s: unpaired `#if`: %s", token.Location, token.Type)
		}
		return nil, fmt.Errorf("%s: expected directive, got %s", token.Location, token.Type)
	}
}

func isMainFunctionIdentifier(ident string) bool {
	switch ident {
	case "main", "wmain", "_tmain", "WinMain", "wWinMain", "_tWinMain":
		return true
	default:
		return false
	}
}

func (p *parser) tryParseMainFunction() bool {
	// consume return type identifier
	p.nextToken()

	p.dropNewlines()
	if len(p.tokensLeft) < 2 || !isMainFunctionIdentifier(p.tokensLeft[0].Content) {
		return false
	}
	p.nextToken()

	p.dropNewlines()
	if p.peekToken() != lexer.TokenType_ParenthesisLeft {
		return false
	}
	p.nextToken()

	return true
}

// A valid macro identifier must follow these rules:
// * First character must be ‘_’ or a letter.
// * Subsequent characters may be ‘_’, letters, or decimal digits.
var macroIdentifierRegex = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// parseValue parses a token as an identifier or integer literal, for use in
// #if/#elif expressions.
func parseValue(token lexer.Token) (Value, error) {
	switch token.Type {
	case lexer.TokenType_LiteralInteger:
		if v, err := parseIntLiteral(token.Content); err == nil {
			return ConstantInt(v), nil
		}
	case lexer.TokenType_Identifier:
		return Ident(token.Content), nil
	}
	return nil, fmt.Errorf("%s: expected %s or %s, got %s", token.Location, lexer.TokenType_LiteralInteger, lexer.TokenType_Identifier, token.Type)
}

// intSuffixRegex matches the C and C++ integer suffixes: u, l and ll, in either
// case and order. The two letters of ll must have the same case.
var intSuffixRegex = regexp.MustCompile(`^(?:[uU](?:l|L|ll|LL)?|(?:l|L|ll|LL)[uU]?)$`)

// skipIntSuffix drops the suffix of an integer literal, for example the L in
// 201703L. The lexer returns it as a separate identifier that starts where the
// literal ends.
func (p *parser) skipIntSuffix(literal lexer.Token) {
	if p.peekToken() != lexer.TokenType_Identifier {
		return
	}
	next := p.tokensLeft[0]
	end := literal.Location
	end.Column += len(literal.Content)
	if next.Location == end && intSuffixRegex.MatchString(next.Content) {
		p.nextToken()
	}
}

// parseIntLiteral parses an integer literal in decimal, octal, or hex form. It
// rejects C suffixes; skipIntSuffix handles those in #if expressions.
func parseIntLiteral(tok string) (int, error) {
	v, err := strconv.ParseInt(tok, 0, 32)
	return int(v), err
}
