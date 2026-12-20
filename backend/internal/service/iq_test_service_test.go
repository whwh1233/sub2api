package service

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExtractHTMLAndSVG(t *testing.T) {
	t.Run("fenced html with animated svg", func(t *testing.T) {
		raw := "这里是一个动画：\n```html\n<!DOCTYPE html><html><body><svg viewBox=\"0 0 400 300\"><circle cx=\"50\" cy=\"50\" r=\"20\"><animateTransform attributeName=\"transform\" type=\"rotate\" from=\"0\" to=\"360\" dur=\"2s\" repeatCount=\"indefinite\"/></circle></svg></body></html>\n```"
		htmlDoc, svg, hasSVG, hasAnim := ExtractHTMLAndSVG(raw)
		require.True(t, hasSVG)
		require.True(t, hasAnim)
		require.Contains(t, htmlDoc, "<!DOCTYPE html>")
		require.Contains(t, svg, "<svg viewBox=")
	})

	t.Run("raw svg without html wrapper gets wrapped", func(t *testing.T) {
		raw := "<svg viewBox=\"0 0 200 200\"><rect width=\"100\" height=\"100\" style=\"animation: spin 2s linear infinite\"/></svg>"
		htmlDoc, svg, hasSVG, hasAnim := ExtractHTMLAndSVG(raw)
		require.True(t, hasSVG)
		require.True(t, hasAnim)
		require.Contains(t, htmlDoc, "<!DOCTYPE html>")
		require.Equal(t, raw, svg)
	})

	t.Run("plain text without svg", func(t *testing.T) {
		htmlDoc, svg, hasSVG, hasAnim := ExtractHTMLAndSVG("sorry I cannot draw that")
		require.False(t, hasSVG)
		require.False(t, hasAnim)
		require.Empty(t, htmlDoc)
		require.Empty(t, svg)
	})
}

func TestParseOpenAIResponsesSSE(t *testing.T) {
	stream := strings.Join([]string{
		`data: {"type":"response.created","response":{"model":"gpt-6.3-astra"}}`,
		`data: {"type":"response.output_text.delta","delta":"<!DOCTYPE html>"}`,
		`data: {"type":"response.output_text.delta","delta":"<html><body><svg></svg></body></html>"}`,
		`data: {"type":"response.completed","response":{"model":"gpt-6.3-astra"}}`,
		`data: [DONE]`,
	}, "\n") + "\n"

	res, err := parseOpenAIResponsesSSE(strings.NewReader(stream))
	require.NoError(t, err)
	require.Equal(t, "gpt-6.3-astra", res.ResponseModel)
	require.Equal(t, "<!DOCTYPE html><html><body><svg></svg></body></html>", res.RawOutput)
}
