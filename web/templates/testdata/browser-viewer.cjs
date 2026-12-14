const assert = require('node:assert/strict');

// Run the actual viewer event handlers against a session that rotates ownership tokens.
class Element {
  constructor() {
    this.style = {};
    this.dataset = {};
    this.handlers = {};
    this.value = '';
  }
  addEventListener(type, handler) { this.handlers[type] = handler; }
  async emit(type, extra = {}) { return this.handlers[type]?.({target: this, preventDefault() {}, ...extra}); }
  removeAttribute(name) { delete this[name]; }
  toggleAttribute() {}
  focus() { doc.activeElement = this; }
  blur() { if (doc.activeElement === this) doc.activeElement = null; }
  getBoundingClientRect() { return {left:20,top:40,width:320,height:240}; }
}
const elements = new Map();
const el = id => {
  if (!elements.has(id)) elements.set(id,new Element());
  return elements.get(id);
};
const doc = new Element();
doc.getElementById = el;
doc.documentElement = new Element();
global.document = doc;
global.window = new Element();
let lastStream;
global.EventSource = class {
  constructor(url) { this.url=url; lastStream=this; }
  addEventListener(name, fn) { this[name]=fn; }
  close() {this.closed=true;}
};
global.Image = class { async decode() {} };
global.localStorage = {getItem() {return null;}};
const root = el('browser-viewer');
Object.assign(root.dataset, {session:'tg:-23:topic:7',agent:'agent',human:'human',expired:'expired',offline:'offline'});
const frame = el('viewer-frame');
Object.assign(frame,{naturalWidth:1024,naturalHeight:768});
const screen = el('viewer-screen');
Object.assign(el('viewer-download').dataset, {waiting:'Waiting',receiving:'Downloading',complete:'Received'});
let download;
let saved = false, remoteEditing = false, frameStatus = 200;
const navigations = [];
let state = 'agent', generation = 1, ticks = 0, inputs = [];
let timer = 0;
const timers = new Map();
global.setTimeout = cb => (timers.set(++timer,cb),timer);
global.clearTimeout = id => timers.delete(id);
const flush = () => new Promise(resolve => setImmediate(resolve));
const latest = () => ({state,download,manual_tabs:true,can_go_back:state === 'human',generation:state === 'absent' ? '' : String(generation),origin:state === 'absent' ? '' : 'https://demo.test',can_save_login:state==='human',login_saved:saved});
global.fetch = async (target, options) => {
  const url = new URL(target,'http://panel.test');
  assert.equal(url.searchParams.get('session_id'),root.dataset.session);
  assert.equal(options.cache,'no-store');
  assert.equal(options.credentials,'same-origin');
  if (url.pathname === '/browser/state') {
    ticks++;
    return Response.json(latest());
  }
  if (url.pathname === '/browser/frame') {
    assert.equal(url.searchParams.get('generation'),String(generation));
    if (frameStatus !== 200) return new Response(null,{status:frameStatus});
    return new Response(new Blob(['frame'], {type:'image/jpeg'}));
  }
  assert.equal(options.method,'POST');
  const body = JSON.parse(options.body);
  if (body.generation !== latest().generation) return new Response(null,{status:409});
  if (url.pathname === '/browser/control') {
    if (body.action === 'navigate') {
      navigations.push(body.url);
      if (body.url.includes('localhost')) return new Response(null,{status:400});
      return Response.json(latest());
    }
    if (body.action === 'save_login' || body.action === 'forget_login') {
      saved = body.action === 'save_login';
      return Response.json(latest());
    }
    state = body.action === 'take' ? 'human':'agent';
    generation++;
    return Response.json(latest());
  }
  assert.equal(state,'human');
  assert.equal(url.pathname,'/browser/input');
  inputs.push(body);
  if (body.action === 'click') return Response.json({editing:remoteEditing});
  return new Response(null,{status:204});
};

(async () => {
  require('../../static/js/browser-viewer.js');
  const settle = async () => {for (let i=0;i<4;i++) await flush();};
  await settle();
  assert.equal(el('viewer-take').hidden,false);
  async function pollDownload(next) {
    download = next;
    const [key, tick] = timers.entries().next().value;
    timers.delete(key);
    await tick();
    await settle();
  }
  assert.equal(el('viewer-download').hidden,true);
  await pollDownload({state:'waiting',received_bytes:0});
  assert.equal(el('viewer-download-label').textContent,'Waiting');
  assert.equal(el('viewer-download-progress').value,undefined);
  await pollDownload({state:'receiving',received_bytes:1024,total_bytes:2048});
  assert.equal(el('viewer-download-progress').value,1024);
  assert.equal(el('viewer-download-size').textContent,'1 KiB / 2 KiB');
  await pollDownload({state:'complete',received_bytes:2048,total_bytes:2048});
  assert.equal(el('viewer-download-progress').hidden,true);
  assert.equal(el('viewer-download-label').textContent,'Received');
  await pollDownload(undefined);
  assert.equal(el('viewer-download').hidden,true);
  const initialStream = lastStream;
  initialStream.pointer({data:'{"x":256,"y":384}'});
  assert.equal(el('viewer-target').hidden,false);
  assert.equal(el('viewer-target').style.left,'25%');
  assert.equal(el('viewer-target').style.top,'50%');
  assert.equal(el('viewer-target').style.width,'7px');
  assert.match(initialStream.url,/browser\/stream.*generation=1/);
  initialStream.onmessage({data:Buffer.from([255,216,255,217]).toString('base64')});
  assert.equal(el('viewer-stream').hidden,false);
  await screen.emit('click',{target:frame,clientX:180,clientY:100});
  assert.equal(inputs.length,0);
  await el('viewer-take').onclick();
  await settle();
  assert.equal(el('viewer-resume').hidden,false);
  const address = el('viewer-address');
  const enter = () => address.onkeydown({key:'Enter',preventDefault() {}});
  address.value = 'https://demo.test';
  enter();
  await settle();
  assert.deepEqual(navigations,['https://demo.test/']);
  root.dataset.invalidAddress = 'Public addresses only';
  address.value = 'http://localhost/';
  enter();
  await settle();
  assert.equal(el('viewer-error').textContent, root.dataset.invalidAddress);
  address.value = 'demo.test/next';
  el('viewer-go').onclick();
  await settle();
  assert.equal(navigations.at(-1),'https://demo.test/next');
  assert.equal(el('viewer-error').hidden,true);
  assert.equal(initialStream.closed,true);
  initialStream.pointer({data:'{"x":50,"y":50}'});
  assert.equal(el('viewer-target').hidden,true);
  initialStream.onmessage({data:'stale'});
  assert.equal(el('viewer-stream').hidden,true);
  assert.equal(saved,false);
  assert.equal(el('viewer-save-login').hidden,false);
  await el('viewer-save-login').onclick();
  await settle();
  assert.equal(saved,true);
  assert.equal(el('viewer-forget-login').hidden,false);
  await screen.emit('click',{target:frame,clientX:180,clientY:100});
  await settle();
  assert.deepEqual(inputs.shift(),{action:'click',frameW:1024,frameH:768,x:512,y:192,generation:'2'});
  Object.assign(frame,{naturalWidth:390,naturalHeight:740});
  frame.getBoundingClientRect = () => ({left:20,top:40,width:195,height:370});
  await screen.emit('click',{target:frame,clientX:214.8,clientY:409.8});
  await settle();
  assert.deepEqual(inputs.shift(),{action:'click',frameW:390,frameH:740,x:389,y:739,generation:'2'});
  delete frame.getBoundingClientRect;
  Object.assign(frame,{naturalWidth:1024,naturalHeight:768});
  assert.equal(doc.activeElement, screen);
  remoteEditing = true;
  await screen.emit('click',{target:frame,clientX:180,clientY:100});
  await settle();
  assert.equal(inputs.shift().action,'click');
  assert.equal(doc.activeElement, el('viewer-text'));
  let wheelCaptured = false;
  await screen.emit('wheel',{clientX:19,clientY:100,deltaY:40,preventDefault() { wheelCaptured = true; }});
  assert.equal(wheelCaptured,false);
  await screen.emit('wheel',{clientX:180,clientY:100,deltaX:3,deltaY:5,deltaMode:1,preventDefault() { wheelCaptured = true; }});
  assert.equal(wheelCaptured,true);
  const wheelScroll = timers.get(timer);
  timers.delete(timer);
  wheelScroll();
  await settle();
  assert.deepEqual(inputs.shift(),{action:'scroll',frameW:1024,frameH:768,x:512,y:192,deltaX:48,deltaY:80,generation:'2'});
  await screen.emit('touchstart',{touches:[{clientX:180,clientY:100}]});
  await screen.emit('touchmove',{touches:[{clientX:180,clientY:60}]});
  await screen.emit('touchend',{changedTouches:[{clientX:180,clientY:60}]});
  const scheduledScroll = timers.get(timer);
  timers.delete(timer);
  scheduledScroll();
  await settle();
  assert.deepEqual(inputs.shift(),{action:'scroll',frameW:1024,frameH:768,x:512,y:192,deltaX:0,deltaY:128,generation:'2'});
  await el('viewer-back').onclick();
  await settle();
  assert.deepEqual(inputs.shift(),{action:'back',generation:'2'});
  const text = el('viewer-text');
  text.value = 'آزمایشی';
  await text.emit('input');
  assert.equal(text.value,'');
  await settle();
  assert.deepEqual(inputs.shift(),{action:'text',text:'آزمایشی',generation:'2'});
  await screen.emit('pointermove',{pointerType:'mouse',buttons:0,clientX:180,clientY:100});
  await screen.emit('pointermove',{pointerType:'mouse',buttons:0,clientX:220,clientY:120});
  const hoverTimer = timers.get(timer);
  timers.delete(timer);
  hoverTimer();
  await settle();
  assert.deepEqual(inputs.shift(),{action:'move',frameW:1024,frameH:768,x:640,y:256,generation:'2'});
  frame.getBoundingClientRect = () => ({left:0,top:0,width:640,height:240});
  await screen.emit('click',{target:frame,clientX:40,clientY:120});
  await settle();
  assert.equal(inputs.length,0); // Ignore clicks in the margins of the fitted image.
  await screen.emit('pointerdown',{target:frame,pointerType:'mouse',button:0,clientX:320,clientY:120});
  await screen.emit('click',{target:frame,clientX:320,clientY:120});
  await settle();
  assert.deepEqual(inputs.shift(),{action:'click',frameW:1024,frameH:768,x:512,y:384,generation:'2'});
  delete frame.getBoundingClientRect;
  const displayedFrame = frame.src;
  generation++; // Remote page changed before the keyboard event arrived.
  frameStatus = 409;
  await screen.emit('keydown',{key:'Enter'});
  await settle();
  assert.equal(screen.hidden,false);
  assert.equal(frame.src,displayedFrame);
  assert.equal(el('viewer-resume').hidden,false);
  assert.equal(inputs.length,0);
  frameStatus = 200;
  assert.equal(el('viewer-error').hidden,false);
  text.value = 'private input';
  doc.hidden = true;
  await doc.emit('visibilitychange');
  assert.equal(screen.hidden,true);
  assert.equal(text.value,'');
  assert.equal(frame.src,undefined);
  assert.equal(timers.size,0);
  assert.equal(state,'human');
  const checks = ticks;
  doc.hidden = false;
  await doc.emit('visibilitychange');
  await settle();
  assert.equal(ticks,checks+1);
  assert.equal(el('viewer-resume').hidden,false);
  await el('viewer-resume').onclick();
  await settle();
  assert.equal(state,'agent');
  assert.equal(el('viewer-back').disabled,true);
  state = 'absent';
  await doc.emit('visibilitychange');
  await settle();
  assert.equal(el('viewer-forget-login').hidden,false);
  await el('viewer-forget-login').onclick();
  await settle();
  assert.equal(saved,false);
})().catch(err=>{console.error(err);process.exitCode=1;});
