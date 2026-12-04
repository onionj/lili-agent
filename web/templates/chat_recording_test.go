package templates

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestChatSendWaitsForFinalRecordingChunk(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is needed to execute the chat recorder JavaScript")
	}
	source, err := os.ReadFile("chat.templ")
	require.NoError(t, err)
	_, recording, found := strings.Cut(string(source), "function showRecordingState(state)")
	require.True(t, found)
	recording, _, found = strings.Cut(recording, "function sendChatMessage(")
	require.True(t, found)
	const browser = `
const assert = require('node:assert/strict');
const {File} = require('node:buffer');
const recordButton = {dataset: {}, setAttribute() {}};
const recordingStatus = {dataset: {}};
const recordIcon = {setAttribute(name, value) { this[name] = value; }};
const microphoneIconPath = 'microphone';
const recordingLabel = {};
const recordingTime = {};
const input = {value: ''};
const document = {getElementById: () => input, activeElement: input};
const sessionStorage = {removeItem() {}};
const oldQueueKey = 'old-queue';
const chatLabels = {voiceIdle:"Record voice",voiceOpening:"Waiting for microphone…",voiceRecording:"Recording voice",voiceFinishing:"Preparing voice…",voiceStop:"Stop recording",noVoiceWasRecordedTryAgain:"No voice was recorded. Try again."};
const signal = {aborted: false};
let chatFiles = [], uploads = [], stoppedTracks = 0;
let activeRecording = null, openingMicrophone = false, submittingRecording = false;
let failRecording = false, errorText;
function addChatFiles(files) { chatFiles.push(...files); return true; }
function renderChatFiles() {}
function showUploadError(message) { errorText = message; }
function autoResize() {}
function sendChatMessage(text, files) { uploads.push({text, files}); }
const media = {mediaDevices: {getUserMedia: async () => ({getTracks: () => [{stop() { stoppedTracks++; }}]})}};
class MediaRecorder {
  static isTypeSupported() { return true; }
  constructor(stream, {mimeType}) { this.mimeType = mimeType; this.state = 'inactive'; }
  start() { this.state = 'recording'; }
  stop() {
    this.state = 'inactive';
    setTimeout(() => {
      if (failRecording) this.onerror();
      else {
        this.ondataavailable({data: new Blob(['final chunk'])});
        this.onstop();
      }
    }, 10);
  }
}
`
	const scenarios = `
(async () => {
  let prevented = false;
  const tap = {button: 0, preventDefault() { prevented = true; }};
  preserveComposerFocus(tap);
  assert.equal(prevented, true);
  assert.equal(document.activeElement, input);
  document.activeElement = null;
  prevented = false;
  preserveComposerFocus(tap);
  assert.equal(prevented, false);

  document.activeElement = input;
  input.value = 'Send a text';
  await handleChatSubmit();
  assert.equal(uploads.shift().text, 'Send a text');
  assert.equal(document.activeElement, input);

  await toggleChatRecording();
  assert.equal(recordingLabel.textContent, 'Recording voice');
  assert.equal(recordingTime.textContent, '00:00');
  assert.equal(recordingStatus.hidden, false);
  assert.equal(recordIcon.d, 'M7 7h10v10H7z');
  const sent = handleChatSubmit();
  await handleChatSubmit();
  assert.equal(recordingLabel.textContent, 'Preparing voice…');
  assert.equal(uploads.length, 0);
  await sent;
  assert.equal(uploads.length, 1);
  assert.equal(await uploads[0].files[0].text(), 'final chunk');
  assert.equal(document.activeElement, input);
  assert.equal(stoppedTracks, 1);
  assert.equal(recordingStatus.hidden, true);
  assert.equal(recordIcon.d, 'microphone');

  await toggleChatRecording();
  await toggleChatRecording();
  await handleChatSubmit();
  assert.equal(uploads.length, 2);
  assert.equal(uploads[1].files.length, 1);

  failRecording = true;
  input.value = 'Keep this draft';
  await toggleChatRecording();
  await handleChatSubmit();
  assert.equal(uploads.length, 2);
  assert.equal(input.value, 'Keep this draft');
  assert.match(errorText, /No voice was recorded/);
})().catch(error => { console.error(error); process.exitCode = 1; });
`
	cmd := exec.Command(node, "-e", browser+"\nconst navigator = media;\nfunction showRecordingState(state)"+recording+scenarios)
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)
}
