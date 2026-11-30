(() => {
  let pending;
  let displayedURL = location.href;

  async function navigate(url, push, formBody) {
    pending?.abort();
    const request = new AbortController();
    pending = request;
    const status = document.getElementById('panel-navigation-status');
    status.textContent = status.dataset.loading;

    try {
      const response = await fetch(url, {
        method: formBody ? 'POST' : 'GET',
        body: formBody,
        signal: request.signal,
        cache: 'no-store',
      });
      if (!response.ok) {
        const plainText = response.headers.get('Content-Type')?.startsWith('text/plain');
        throw new Error(formBody && plainText ? await response.text() : '');
      }
      const page = new DOMParser().parseFromString(await response.text(), 'text/html');
      if (request.signal.aborted) return;
      if (!page.body.hasAttribute('data-lili-panel')) {
        location.assign(response.url);
        return;
      }

      const destination = formBody && !response.redirected ? location.href : response.url;
      if (push && destination !== displayedURL) history.pushState(null, '', destination);
      else if (destination !== location.href) history.replaceState(null, '', destination);
      displayedURL = destination;
      document.querySelector('#panel-dialog[open]')?.close('cancel');
      document.body.dispatchEvent(new Event('lili:before-panel-swap'));
      document.title = page.title;
      document.documentElement.lang = page.documentElement.lang;
      document.documentElement.dir = page.documentElement.dir;
      document.body.className = page.body.className;
      htmx.swap(document.body, page.body.innerHTML, { swapStyle: 'innerHTML', settleDelay: 0 });
      updatePanelChrome();
      document.querySelector('[autofocus]')?.focus({ preventScroll: true });
    } catch (error) {
      if (!request.signal.aborted) status.textContent = formBody && error.message || status.dataset.error;
    } finally {
      if (pending === request) pending = undefined;
    }
  }

  document.addEventListener('click', (event) => {
    if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey ||
        event.shiftKey || event.altKey) return;
    const link = event.target.closest('a[data-panel-link]');
    if (!link || link.target || link.hasAttribute('download') || link.origin !== location.origin ||
        link.hash || !window.htmx?.swap) return;
    event.preventDefault();
    navigate(link.href, true);
  });

  document.addEventListener('submit', async (event) => {
    const form = event.target;
    if (event.defaultPrevented || !form.matches('form[data-panel-form]') || !window.htmx?.swap) return;
    event.preventDefault();
    if (form.dataset.submitting) return;
    form.dataset.submitting = 'true';
    if (form.dataset.confirm && !(await window.LiliDialog.confirm(form.dataset.confirm))) {
      delete form.dataset.submitting;
      return;
    }
    if (!form.isConnected) return;
    const data = new URLSearchParams(new FormData(form, event.submitter));
    navigate(form.action, true, data).finally(() => { delete form.dataset.submitting; });
  });

  window.addEventListener('popstate', () => {
    if (location.href !== displayedURL) navigate(location.href, false);
    else if (pending) {
      pending.abort();
      document.getElementById('panel-navigation-status').textContent = '';
    }
  });
})();
