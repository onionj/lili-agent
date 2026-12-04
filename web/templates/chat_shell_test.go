package templates

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestChatShellKeepsVisibleViewportAndSidebarInSync(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is needed to exercise the chat shell")
	}
	out, err := exec.Command(node, "-e", `
const assert = require('node:assert/strict');
const fs = require('node:fs');
const events = {};
const viewEvents = {};
const properties = new Map(), attrs = new Set();
const viewport = {height: 740, offsetTop: 0, scale: 1, addEventListener: (name, handler) => viewEvents[name] = handler};
const sidebar = {toggleAttribute() {}, contains: () => false};
const toggle = {setAttribute: (_, value) => toggle.expanded = value};
const chat = {
  querySelector: id => id.includes('toggle') ? toggle : sidebar,
  contains: () => true,
  toggleAttribute: (key, on) => on ? attrs.add(key) : attrs.delete(key),
  hasAttribute: key => attrs.has(key),
  dataset: {}
};
global.localStorage = {getItem() {throw new Error('storage is disabled')}};
global.window = {
  matchMedia: () => ({matches: true, addEventListener() {}}),
  visualViewport: viewport, addEventListener() {}
};
global.document = {
  documentElement: {style: {setProperty: (key, value) => properties.set(key, value), removeProperty: key => properties.delete(key)}},
  getElementById: () => chat,
  addEventListener: (name, handler) => events[name] = handler
};
eval(fs.readFileSync('../static/js/chat-shell.js','utf8'));
assert.equal(toggle.expanded, 'false');
assert.equal(properties.get('--chat-viewport-height'), '740px');
viewport.height = 402;
viewport.offsetTop = 90;
viewEvents.resize();
viewEvents.scroll();
assert.equal(properties.get('--chat-viewport-height'), '402px');
assert.equal(properties.get('--chat-viewport-top'), '90px');
events.click({button: 0, target: {closest: selector => selector === '#chat-sidebar-toggle'}});
assert.equal(toggle.expanded, 'true');
events.click({button: 0, target: {closest: selector => selector.includes('data-session-key')}});
assert.equal(toggle.expanded, 'false');
viewport.height = 740;
viewport.offsetTop = 0;
viewEvents.resize();
assert.equal(properties.get('--chat-viewport-height'), '740px');
assert.equal(properties.get('--chat-viewport-top'), '0px');
viewport.scale = 1.5;
viewEvents.resize();
assert.equal(properties.size, 0);
`).CombinedOutput()
	require.NoError(t, err, "%s", out)
}

func TestChatEnterInsertsNewlineOnMobile(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is needed to exercise the composer keyboard handler")
	}
	source, err := os.ReadFile("chat.templ")
	require.NoError(t, err)
	_, handler, found := strings.Cut(string(source), "function handleKeyDown(e)")
	require.True(t, found)
	handler, _, found = strings.Cut(handler, "function refreshHeartbeat()")
	require.True(t, found)
	const browser = `
const assert = require('node:assert/strict');
const compactNavigation = {matches: false};
let sends = 0;
function closeSlashMenu() {}
function handleChatSubmit() { sends++; }
`
	const cases = `
function enter({compact = false, shiftKey = false, isComposing = false} = {}) {
  compactNavigation.matches = compact;
  let prevented = false;
  handleKeyDown({key: 'Enter', shiftKey, isComposing, preventDefault() { prevented = true; }});
  return prevented;
}
assert.equal(enter({compact: true}), false);
assert.equal(enter({shiftKey: true}), false);
assert.equal(enter({isComposing: true}), false);
assert.equal(sends, 0);
assert.equal(enter(), true);
assert.equal(sends, 1);
`
	out, err := exec.Command(node, "-e", browser+"\nfunction handleKeyDown(e)"+handler+cases).CombinedOutput()
	require.NoError(t, err, "%s", out)
}
