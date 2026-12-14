(() => {
  'use strict';
  const viewer = document.getElementById('browser-viewer');
  if (!viewer) return;
  const labels = viewer.dataset;
  const byID = name => document.getElementById('viewer-' + name);
  const screen = byID('screen'), frame = byID('frame'), entry = byID('text');
  const status = byID('status'), take = byID('take'), resume = byID('resume');
  const idleForm = byID('idle'), idleMinutes = byID('idle-minutes');
  const error = byID('error'), address = byID('address');
  let currentOrigin = '', displayAddress = '', focusAddressOn = '', addressGeneration = '';
  let manualTabs = false, tabLimit = 0;
  const endpoint = (name, generation) => {
    const query = new URLSearchParams({session_id: labels.session});
    if (generation) query.set('generation', generation);
    return '/browser/' + name + '?' + query;
  };
  let state = 'absent', generation = '', shownGeneration = '', showing = '';
  let timer, active, stopped = false, changing = false;
  let inputQueue = Promise.resolve(), queueLength = 0;
  let scrollY = 0, scrollX = 0, scrollTimer;
  let dragStart, touchStart, suppressClick = false, compositionTimer;
  let privateTabs = false, canGoBack = false, canSave = false, saved = false, savedOrigin = '';
  const save = byID('save-login'), forget = byID('forget-login');
  const vault = window.attachBrowserVault?.(post);

  const live = byID('stream');
  let streamGeneration = '', streamSince = 0, streamRetry = 0, events, liveURL;
  function stopStream() {
    events?.close();
    events = undefined;
    streamGeneration = '';
  }
  function clearLive() {
    live.hidden = true;
    live.removeAttribute('src');
    if (liveURL) URL.revokeObjectURL(liveURL);
    liveURL = undefined;
  }
  function stream(gen) {
    if (typeof EventSource === 'undefined' || Date.now() < streamRetry) return;
    if (streamGeneration === gen && Date.now()-streamSince<21000) return;
    stopStream();
    streamGeneration = gen;
    streamSince = Date.now();
    const source = new EventSource(endpoint('stream',gen));
    events = source;
    source.addEventListener('pointer', event => {
      if (source === events && gen === shownGeneration) showPointer(JSON.parse(event.data));
    });
    source.onmessage = event => {
      if (source !== events || gen !== shownGeneration) return;
      const bytes = Uint8Array.from(atob(event.data), ch => ch.charCodeAt(0));
      const previous = liveURL;
      liveURL = URL.createObjectURL(new Blob([bytes],{type:'image/jpeg'}));
      live.src = liveURL;
      live.hidden = false;
      if (previous) URL.revokeObjectURL(previous);
    };
    source.onerror = () => {
      if (source !== events) return;
      stopStream();
      streamRetry = Date.now()+2500;
    };
  }
  function discardFrame() {
    stopStream();
    clearLive();
    byID('target').hidden = true;
    shownGeneration = '';
    screen.hidden = true;
    frame.removeAttribute('src');
    if (showing) URL.revokeObjectURL(showing);
    showing = '';
    entry.value = '';
    clearTimeout(scrollTimer);
    scrollTimer = undefined;
    scrollX = scrollY = 0;
    dragStart = touchStart = undefined;
    clearTimeout(compositionTimer);
  }
  const tabBar = byID('tabs');
  const tabItems = new Map();
  function createTab(id) {
    const item = document.createElement('div'), button = document.createElement('button'), close = document.createElement('button');
    const badge = document.createElement('span'), image = document.createElement('img'), title = document.createElement('span');
    item.className = 'viewer-tab';
    button.type = close.type = 'button';
    button.className = 'viewer-tab-select';
    close.className = 'viewer-tab-close';
    close.textContent = '×';
    badge.className = 'viewer-tab-icon';
    badge.setAttribute('aria-hidden', 'true');
    image.alt = '';
    image.hidden = true;
    image.onerror = () => { image.hidden = true; };
    title.className = 'viewer-tab-title';
    title.dir = 'auto';
    button.onclick = () => control('switch_tab', id);
    close.onclick = () => control('close_tab', id);
    badge.append(image);
    button.append(badge, title);
    item.append(button, close);
    tabBar.append(item);
    const ui = {item, button, close, badge, title, image};
    tabItems.set(id, ui);
    return ui;
  }
  function updateIcon(ui, encoded) {
    if (ui.encoded === encoded) return;
    if (ui.objectURL) URL.revokeObjectURL(ui.objectURL);
    ui.encoded = encoded;
    ui.objectURL = '';
    ui.image.removeAttribute('src');
    ui.image.hidden = true;
    if (!encoded || encoded.length > 4096 || !/^iVBORw0KGgo[A-Za-z0-9+/]*={0,2}$/.test(encoded)) return;
    try {
      const bytes = Uint8Array.from(atob(encoded), ch => ch.charCodeAt(0));
      ui.objectURL = URL.createObjectURL(new Blob([bytes], {type:'image/png'}));
      ui.image.src = ui.objectURL;
      ui.image.hidden = false;
    } catch { /* Leave the site initial visible. */ }
  }
  function revealTab(item) {
    if (!item) return;
    const strip = tabBar.getBoundingClientRect(), rect = item.getBoundingClientRect();
    if (rect.left < strip.left) tabBar.scrollBy(rect.left - strip.left, 0);
    else if (rect.right > strip.right) tabBar.scrollBy(rect.right - strip.right, 0);
  }
  if (typeof ResizeObserver !== 'undefined') {
    new ResizeObserver(() => revealTab(tabBar.querySelector('.is-active'))).observe(tabBar);
  }
  if (typeof MutationObserver !== 'undefined') {
    new MutationObserver(() => revealTab(tabBar.querySelector('.is-active')))
      .observe(document.documentElement, {attributes:true, attributeFilter:['dir']});
  }
  function showTabs(tabs) {
    tabBar.hidden = !tabs.length;
    for (const [id, ui] of tabItems) {
      if (!tabs.some(tab => tab.id === id)) {
        if (ui.objectURL) URL.revokeObjectURL(ui.objectURL);
        ui.item.remove();
        tabItems.delete(id);
      }
    }
    for (const tab of tabs) {
      const ui = tabItems.get(tab.id) || createTab(tab.id);
      const label = (tab.private ? tabBar.dataset.private + ' · ' : '') + (tab.title || tab.host || tabBar.dataset.blank);
      if (ui.title.textContent !== label) ui.title.textContent = label;
      ui.button.title = [tab.title, tab.host].filter(Boolean).join(' · ') || label;
      ui.close.title = tabBar.dataset.close + ' · ' + label;
      ui.close.setAttribute('aria-label', ui.close.title);
      ui.badge.dataset.letter = (tab.host?.replace(/^www\./i,'')[0] || '○').toUpperCase();
      updateIcon(ui, tab.icon);
      if (tab.active && ui.button.getAttribute('aria-pressed') !== 'true') {
        requestAnimationFrame(() => revealTab(ui.item));
      }
      ui.item.classList.toggle('is-active', tab.active);
      ui.button.setAttribute('aria-pressed', String(tab.active));
    }
  }
  function controls() {
    const ready = !!generation && shownGeneration === generation;
    take.hidden = state !== 'agent';
    resume.hidden = state !== 'human';
    resume.disabled = take.disabled = changing || queueLength > 0;
    const manual = manualTabs && state === 'human' && byID('checkout').hidden;
    for (const ui of tabItems.values()) {
      ui.button.disabled = state !== 'human' || !ready || changing || queueLength > 0 || !byID('checkout').hidden;
      ui.close.hidden = !manual;
      ui.close.disabled = ui.button.disabled;
    }
    address.readOnly = !manual || (!ready && !addressGeneration) || changing;
    byID('go').hidden = !manual;
    byID('go').disabled = address.readOnly;
    if (manual && ready && !changing && focusAddressOn === generation) {
      focusAddressOn = '';
      address.focus({preventScroll:true});
    }
    byID('add-tab').hidden = !manual;
    const atLimit = tabLimit > 0 && tabItems.size >= tabLimit;
    byID('add-tab').disabled = !ready || changing || queueLength > 0 || atLimit;
    byID('private-tab').hidden = !manual || !privateTabs;
    byID('private-tab').disabled = byID('add-tab').disabled;
    byID('add-tab').title = atLimit ? tabBar.dataset.limit.replace('%d', String(tabLimit)) : tabBar.dataset.blank;
    byID('worker-update').hidden = state === 'absent' || manualTabs;
    byID('window').hidden = state === 'absent';
    byID('back').disabled = state !== 'human' || !ready || !canGoBack || changing || queueLength > 0;
    screen.toggleAttribute('data-manual', state === 'human' && ready);
    const offerSave = state === 'human' && ready && canSave && !!currentOrigin;
    vault?.(offerSave ? generation : '', currentOrigin);
    save.hidden = !offerSave;
    save.textContent = saved && savedOrigin !== currentOrigin ? labels.replace : labels.save;
    forget.hidden = !saved;
    byID('saved').hidden = !saved;
    byID('saved-origin').textContent = saved ? savedOrigin : '';
    byID('save-origin').textContent = offerSave ? currentOrigin : '';
    byID('save-help').hidden = !offerSave;
    byID('login').hidden = !saved && !offerSave;
    save.disabled = forget.disabled = changing || queueLength > 0;

  }
  let lastPointer = '', currentPointer, viewportWidth, viewportHeight;
  if (typeof ResizeObserver !== 'undefined') new ResizeObserver(() => showPointer(currentPointer)).observe(frame);
  function showPointer(point) {
    currentPointer = point;
    const target = byID('target');
    target.hidden = state !== 'agent' || !point;
    if (target.hidden) return;
    const bounds = frame.getBoundingClientRect();
    if (!bounds.width || !bounds.height) return;
    const area = frameArea(bounds);
    const remoteWidth = viewportWidth || frame.naturalWidth || 1024;
    const remoteHeight = viewportHeight || frame.naturalHeight || 768;
    const scale = Math.min(area.width / remoteWidth, area.height / remoteHeight);
    target.style.width = Math.max(7, Math.min(16, 15 * scale)) + 'px';
    target.style.left = (100 * (area.left - bounds.left + area.width * Math.min(1, point.x / remoteWidth)) / bounds.width) + '%';
    target.style.top = (100 * (area.top - bounds.top + area.height * Math.min(1, point.y / remoteHeight)) / bounds.height) + '%';
    const key = [generation,point.x,point.y,point.clicked].join(':');
    if (lastPointer !== key && point.clicked && !window.matchMedia('(prefers-reduced-motion: reduce)').matches) {
      target.animate([{opacity:0.4},{opacity:1}], {duration:220});
    }
    lastPointer = key;
  }
  function showDownload(download) {
    const panel = byID('download');
    if (!panel) return;
    panel.hidden = !download || !panel.dataset[download.state];
    if (panel.hidden) return;
    const label = byID('download-label');
    const text = panel.dataset[download.state];
    if (label.textContent !== text) label.textContent = text;
    const meter = byID('download-progress');
    meter.hidden = !['waiting', 'receiving'].includes(download.state);
    if (download.total_bytes > 0) {
      meter.max = download.total_bytes;
      meter.value = download.received_bytes;
    } else {
      meter.removeAttribute('value');
    }
    const format = new Intl.NumberFormat(document.documentElement.lang, {maximumFractionDigits: 1});
    const size = bytes => bytes < 1024 ? format.format(bytes) + ' B' :
      bytes < 1048576 ? format.format(bytes / 1024) + ' KiB' : format.format(bytes / 1048576) + ' MiB';
    byID('download-size').textContent = download.total_bytes > 0 && !meter.hidden
      ? size(download.received_bytes) + ' / ' + size(download.total_bytes)
      : download.received_bytes > 0 ? size(download.received_bytes) : '';
  }
  function updateState(next) {
    const changed = generation !== (next.generation || '') || state !== next.state;
    const editingAddress = document.activeElement === address && addressGeneration &&
      addressGeneration === next.address_generation && state === 'human' && next.state === 'human';
    if (next.state === 'absent' || next.blank) discardFrame();
    else if (changed) {
      stopStream();
      shownGeneration = '';
      dragStart = touchStart = undefined;
    }
    viewportWidth = next.viewport_width || 0;
    viewportHeight = next.viewport_height || 0;
    state = next.state;
    generation = next.generation || '';
    addressGeneration = next.address_generation || '';
    currentOrigin = next.origin || '';
    const location = currentOrigin ? currentOrigin + (next.pathname || '') : '';
    if (!editingAddress && (changed || displayAddress !== location)) address.value = address.title = location;
    displayAddress = location;
    manualTabs = !!next.manual_tabs;
    tabLimit = next.tab_limit || 0;
    canGoBack = !!next.can_go_back;
    showTabs(next.tabs || []);
    showDownload(next.download);
    idleForm.hidden = state === 'absent';
    if (document.activeElement !== idleMinutes) idleMinutes.value = next.idle_override ?? '';
    const profile = byID('profile');
    if (profile) {
      profile.hidden = !next.profile || !!next.tabs?.some(tab => tab.active && tab.private);
      if (!profile.hidden) {
        profile.textContent = profile.title = next.profile.id === 'shared' ? profile.dataset.shared : next.profile.name;
        profile.style.borderInlineStartColor = next.profile.color;
      }
    }
    const payment = state === 'human' && next.payment;
    byID('checkout').hidden = !payment;
    byID('checkout-origin').textContent = payment ? payment.origin : '';
    byID('checkout-total').textContent = payment ? payment.amount + ' ' + payment.currency : '';
    showPointer(next.target);
    privateTabs = !!next.private_tabs;
    canSave = !!next.can_save_login;
    saved = !!next.login_saved;
    savedOrigin = next.saved_origin || '';
    if (status.textContent !== labels[state]) status.textContent = labels[state];
    if (next.blank) shownGeneration = generation;
    controls();
  }
  function failure(code) {
    discardFrame();
    state = 'absent';
    showTabs([]);
    if (byID('profile')) byID('profile').hidden = true;
    byID('checkout').hidden = true;
    generation = '';
    addressGeneration = '';
    saved = canSave = false;
    savedOrigin = '';
    currentOrigin = displayAddress = address.value = address.title = '';
    controls();
    if (code === 401 || code === 403) {
      stopped = true;
      status.textContent = code === 401 ? labels.expired : labels.denied;
      byID('sign-in').hidden = code !== 401;
    } else {
      status.textContent = labels.offline;
    }
  }
  async function get(name, gen, signal) {
    const response = await fetch(endpoint(name, gen), {signal, cache: 'no-store', credentials: 'same-origin', redirect: 'error'});
    if (!response.ok) throw response.status;
    return response;
  }
  async function poll() {
    if (document.hidden || stopped || active) return;
    const controller = new AbortController();
    active = controller;
    let delay = 2000;
    let pendingURL = '', receivedState = false;
    try {
      const current = await (await get('state', '', controller.signal)).json();
      if (controller.signal.aborted) return;
      receivedState = true;
      updateState(current);
      if (current.state === 'absent' || current.blank) return;
      if (shownGeneration === current.generation && streamGeneration && Date.now()-streamSince < 21000) {
        delay = 1000;
        return;
      }
      const response = await get('frame', current.generation, controller.signal);
      const blob = await response.blob();
      pendingURL = URL.createObjectURL(blob);
      const next = new Image();
      next.src = pendingURL;
      await next.decode();
      if (controller.signal.aborted || current.generation !== generation) return;
      const previous = showing;
      showing = pendingURL;
      pendingURL = '';
      frame.src = showing;
      clearLive();
      shownGeneration = generation;
      screen.hidden = false;
      stream(current.generation);
      controls();
      if (previous) URL.revokeObjectURL(previous);
      delay = state === 'human' ? 350 : 850;
    } catch (reason) {
      if (!controller.signal.aborted) {
        if (reason === 401 || reason === 403 || (reason === 404 && !receivedState)) failure(reason);
        delay = reason === 409 ? 50 : 2500;
      }
    } finally {
      if (pendingURL) URL.revokeObjectURL(pendingURL);
      if (active === controller) {
        active = undefined;
        if (!document.hidden && !stopped) timer = setTimeout(poll, delay);
      }
    }
  }
  function interrupt() {
    clearTimeout(timer);
    active?.abort();
    active = undefined;
  }
  async function post(name, body) {
    const response = await fetch(endpoint(name), {
      method: 'POST', credentials: 'same-origin', cache: 'no-store', redirect: 'error',
      headers: {'Content-Type':'application/json'}, body: JSON.stringify(body)
    });
    if (!response.ok) {
      if (response.status === 401 || response.status === 403) failure(response.status);
      throw response.status;
    }
    return response;
  }
  function unconfirmed(message = labels.failed) {
    error.hidden = false;
    error.textContent = message;
  }
  async function control(action, tab, url, privateTab, idleOverride) {
    const forgetClosed = action === 'forget_login' && state === 'absent' && saved;
    const controlGeneration = action === 'navigate' && addressGeneration ? addressGeneration : generation;
    if ((!controlGeneration && !forgetClosed) || changing || queueLength) return;
    changing = true;
    controls();
    interrupt();
    error.hidden = true;
    try {
      const next = await (await post('control', {action, generation: controlGeneration, tab, url, private:privateTab, idle_minutes:idleOverride})).json();
      if (action === 'new_tab') focusAddressOn = next.generation;
      updateState(next);
    } catch (reason) {
      if (action !== 'navigate') unconfirmed();
      else if (reason === 400) unconfirmed(labels.invalidAddress);
      else if (reason === 409) unconfirmed(labels.pageChanged);
      else if (reason === 429) unconfirmed(labels.busy);
      else if (!stopped) unconfirmed(labels.navigationFailed);
    }
    finally {
      changing = false;
      controls();
      poll();
    }
  }
  function input(command) {
    const observed = shownGeneration;
    if (!observed || observed !== generation || state !== 'human' || changing || stopped) return;
    if (queueLength >= 128) { unconfirmed(); return; }
    queueLength++;
    controls();
    inputQueue = inputQueue.then(async () => {
      if (document.hidden || shownGeneration !== observed || state !== 'human') return;
      if (command.action !== 'move') error.hidden = true;
      const response = await post('input', {...command, generation: observed});
      if (command.action === 'click' && response.status === 200) {
        const {editing} = await response.json();
        if (shownGeneration !== observed || ![screen, entry].includes(document.activeElement)) return;
        entry.inputMode = editing ? 'text' : 'none';
        (editing ? entry : screen).focus({preventScroll:true});
      }
    }).catch(() => {
      if (!stopped && command.action !== 'move') unconfirmed();
      if (!stopped && command.action !== 'move') shownGeneration = '';
      controls();
    }).finally(() => {
      queueLength--;
      controls();
      if (!queueLength && !stopped && (!streamGeneration || command.action === 'back')) { interrupt(); poll(); }
    });
  }
  byID('private-tab').onclick = () => control('new_tab', undefined, undefined, true);
  byID('add-tab').onclick = () => control('new_tab');
  async function navigate() {
    if (address.readOnly) return;
    const value = address.value.trim();
    if (!value) return;
    let target;
    try {
      const explicit = /^[a-z][a-z0-9+.-]*:/i.test(value);
      target = new URL(explicit ? value : 'https://' + value);
      if (!['http:', 'https:'].includes(target.protocol) || target.username || target.password || target.href.length > 4000) throw new Error();
    } catch { unconfirmed(labels.invalidAddress); return; }
    const observed = addressGeneration || shownGeneration;
    if (queueLength) await inputQueue;
    if (!observed || observed !== (addressGeneration || shownGeneration) || address.readOnly || queueLength) {
      unconfirmed(labels.pageChanged);
      return;
    }
    address.blur();
    await control('navigate', undefined, target.href);
  }
  byID('go').onclick = navigate;
  address.onkeydown = event => {
    if (address.readOnly || event.isComposing) return;
    if (event.key === 'Escape') { address.value = displayAddress; return; }
    if (event.key !== 'Enter') return;
    event.preventDefault();
    navigate();
  };
  address.onfocus = () => address.select();
  idleForm.onsubmit = event => {
    event.preventDefault();
    if (!idleForm.reportValidity()) return;
    control('set_idle', undefined, undefined, undefined, idleMinutes.value === '' ? null : Number(idleMinutes.value));
  };
  save.onclick = () => control('save_login');
  forget.onclick = () => control('forget_login');
  take.onclick = () => control('take');
  resume.onclick = () => control(resume.hasAttribute?.('data-job') ? 'close_job_view' : 'resume');
  // The image fills the available area while preserving the remote viewport's aspect ratio.
  function frameArea(bounds = frame.getBoundingClientRect()) {
    const width = frame.naturalWidth || 1024, height = frame.naturalHeight || 768;
    const fit = Math.min(bounds.width / width, bounds.height / height);
    return {
      left: bounds.left + (bounds.width - width * fit) / 2,
      top: bounds.top + (bounds.height - height * fit) / 2,
      width: width * fit,
      height: height * fit
    };
  }
  function insideFrame(event) {
    const rect = frameArea();
    return event.clientX >= rect.left && event.clientX < rect.left + rect.width &&
      event.clientY >= rect.top && event.clientY < rect.top + rect.height;
  }
  function point(clientX, clientY) {
    const rect = frameArea();
    const scale = (offset, displayed, pixels) =>
      Math.max(0, Math.min(pixels - 1, Math.floor(offset * pixels / displayed)));
    const pixels = frame;
    return {
      frameW:pixels.naturalWidth,frameH:pixels.naturalHeight,
      x:scale(clientX - rect.left, rect.width, pixels.naturalWidth),
      y:scale(clientY - rect.top, rect.height, pixels.naturalHeight)
    };
  }
  screen.addEventListener('click', event => {
    if (state !== 'human' || event.target !== frame || !insideFrame(event)) return;
    if (suppressClick) { suppressClick = false; return; }
    // Keep an immediate IME commit on a touch tap in order behind the remote click.
    // The soft keyboard is requested only after the remote control confirms editing.
    const touch = event.pointerType === 'touch' || event.sourceCapabilities?.firesTouchEvents;
    entry.inputMode = 'none';
    (touch ? entry : screen).focus({preventScroll:true});
    input({action:event.detail === 2 ? 'double_click' : 'click', ...point(event.clientX,event.clientY)});
  });
  screen.addEventListener('pointerdown', event => {
    suppressClick = false;
    hover = undefined;
    if (event.pointerType === 'mouse' && state === 'human' && event.button===0) event.target.setPointerCapture?.(event.pointerId);
    dragStart = event.pointerType === 'mouse' && event.button === 0 && state === 'human' ?
      {x:event.clientX, y:event.clientY, generation:shownGeneration} : undefined;
  });
  let hover, hoverTimer;
  function flushHover() {
    hoverTimer = undefined;
    const pending = hover;
    if (!pending || pending.generation !== shownGeneration) return;
    if (queueLength) {
      hoverTimer = setTimeout(flushHover, 55);
      return;
    }
    hover = undefined;
    input(pending.command);
  }
  screen.addEventListener('pointermove', event => {
    if (event.pointerType !== 'mouse' || event.buttons || state !== 'human' || !shownGeneration || !insideFrame(event)) return;
    hover = {generation: shownGeneration, command: {action:'move', ...point(event.clientX,event.clientY)}};
    if (hoverTimer === undefined) hoverTimer = setTimeout(flushHover, 55);
  });
  screen.addEventListener('pointerleave', () => { hover = undefined; });
  screen.addEventListener('pointerup', event => {
    const start = dragStart; dragStart = undefined;
    if (!start || start.generation !== shownGeneration || Math.hypot(event.clientX-start.x,event.clientY-start.y)<4) return;
    suppressClick = true;
    const end = point(event.clientX,event.clientY);
    input({action:'drag', ...point(start.x,start.y), to_x:end.x, to_y:end.y});
  });
  screen.addEventListener('pointercancel', () => {dragStart=undefined;});
  screen.addEventListener('wheel', event => {
    if (state !== 'human' || !shownGeneration || event.ctrlKey || !insideFrame(event)) return;
    event.preventDefault();
    scrollX += (event.deltaX || 0) * (event.deltaMode === 1 ? 16 : event.deltaMode === 2 ? 600 : 1);
    scrollY += event.deltaY * (event.deltaMode === 1 ? 16 : event.deltaMode === 2 ? 600 : 1);
    const at = point(event.clientX, event.clientY);
    flushScroll(at);
  }, {passive:false});
  function flushScroll(at) {
    if (scrollTimer !== undefined) return;
    scrollTimer = setTimeout(() => {
      scrollTimer = undefined;
      input({action:'scroll',...at,deltaX:Math.round(Math.max(-1500,Math.min(1500,scrollX))),deltaY:Math.round(Math.max(-1500,Math.min(1500,scrollY)))});
      scrollX = scrollY = 0;
    },45);
  }
  screen.addEventListener('touchstart', event => {
    const touch = event.touches[0];
    touchStart = state === 'human' && shownGeneration && event.touches.length === 1 && insideFrame(touch) ?
      {x:touch.clientX,y:touch.clientY,at:point(touch.clientX,touch.clientY),generation:shownGeneration} : undefined;
  }, {passive:true});
  screen.addEventListener('touchcancel', () => { touchStart = undefined; }, {passive:true});
  function swipe(event, touch) {
    if (!touchStart || !touch || touchStart.generation !== shownGeneration) return;
    const dx = touchStart.x-touch.clientX, dy = touchStart.y-touch.clientY;
    if (Math.max(Math.abs(dx), Math.abs(dy)) < (touchStart.moved ? 1 : 8)) return;
    event.preventDefault();
    suppressClick = true;
    const rect = frameArea();
    scrollX += dx * frame.naturalWidth / rect.width;
    scrollY += dy * frame.naturalHeight / rect.height;
    touchStart.x = touch.clientX;
    touchStart.y = touch.clientY;
    touchStart.moved = true;
    flushScroll(touchStart.at);
  }
  screen.addEventListener('touchmove', event => {
    if (event.touches.length !== 1) {touchStart=undefined;return;}
    swipe(event,event.touches[0]);
  }, {passive:false});
  screen.addEventListener('touchend', event => {
    swipe(event,event.changedTouches[0]);
    touchStart=undefined;
  }, {passive:false});
  const directKeys = new Set(['Tab','Enter','Backspace','Delete','Escape','ArrowLeft','ArrowRight','ArrowUp','ArrowDown','Home','End','PageUp','PageDown']);
  screen.addEventListener('keydown', event => {
    if (state !== 'human' || event.altKey || event.isComposing) return;
    if (event.ctrlKey || event.metaKey) {
      if (/^[azy]$/i.test(event.key)) {
        event.preventDefault();
        input({action:'key',key:(event.metaKey?'Meta':'Control')+'+'+(event.shiftKey?'Shift+':'')+event.key.toLowerCase()});
      }
      return;
    }
    if (directKeys.has(event.key) || /^[ -~]$/.test(event.key)) {
      if (event.key === 'Escape') { entry.blur(); screen.blur(); }
      event.preventDefault();
      input({action:'key',key:event.key === 'Tab' && event.shiftKey ? 'Shift+Tab' : event.key});
    }
  });
  // IMEs, dictation and mobile keyboards commit text via input, often without a printable keydown.
  let composing = false;
  function commitText() {
    const text = entry.value;
    entry.value = '';
    if (text) input({action:'text',text});
  }
  entry.addEventListener('compositionstart', () => {composing=true;});
  entry.addEventListener('compositionend', () => {composing=false;compositionTimer=setTimeout(commitText,0);});
  entry.addEventListener('input', event => {
    if (!composing && !event.isComposing) {clearTimeout(compositionTimer);commitText();}
  });
  entry.addEventListener('beforeinput', event => {
    const key = {deleteContentBackward:'Backspace',deleteContentForward:'Delete',insertLineBreak:'Enter',insertParagraph:'Enter'}[event.inputType];
    if (key && !event.isComposing) {event.preventDefault();input({action:'key',key});}
  });
  byID('back').onclick = () => input({action:'back'});
  function visibility() {
    interrupt();
    discardFrame();
    controls();
    if (!document.hidden) poll();
  }
  document.addEventListener('visibilitychange', visibility);
  window.addEventListener('pagehide', () => { interrupt(); discardFrame(); controls(); });
  window.addEventListener('pageshow', () => { if (!active && !showing) poll(); });
  poll();
})();
