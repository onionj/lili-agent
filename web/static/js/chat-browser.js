// The parent owns layout only. Private input and frames stay in the authenticated viewer.
customElements.define('chat-browser-dock', class extends HTMLElement {
  connectedCallback() {
    this.life = new AbortController();
    const {signal} = this.life;
    this.frame = this.querySelector('iframe');
    const root = this.closest('#chat-window');
    const toggle = root.querySelector('.chat-browser-link');
    const key = 'lili-browser-hidden:' + this.dataset.session;
    let dismissed = false, checking = false;
    try { dismissed = sessionStorage.getItem(key) === '1'; } catch {}
    const views = this.querySelector('[data-browser-views]');
    let selected = this.dataset.session;
    const showFrame = () => {
      const path = '/browser/embed?session_id=' + encodeURIComponent(selected);
      if (this.frame.getAttribute('src') !== path) this.frame.src = path;
    };
    views.addEventListener('click', event => {
      const button = event.target.closest('button[data-session]');
      if (!button) return;
      selected = button.dataset.session;
      markSelected();
      if (!this.hidden) showFrame();
    }, {signal});
    const markSelected = () => {
      for (const button of views.children) button.setAttribute('aria-pressed', String(button.dataset.session === selected));
    };
    const setOpen = (open, manual) => {
      if (manual) {
        dismissed = !open;
        try { sessionStorage.setItem(key, open ? '0' : '1'); } catch {}
      }
      this.hidden = !open;
      toggle.setAttribute('aria-expanded', String(open));
      if (open && !this.frame.hasAttribute('src')) {
        showFrame();
      } else if (!open) {
        this.frame.removeAttribute('src');
        root.removeAttribute('data-browser-expanded');
        expand.textContent = expand.dataset.expand;
        expand.setAttribute('aria-pressed','false');
      }
    };
    const expand = this.querySelector('[data-expand-browser]');
    expand.addEventListener('click', () => {
      const expanded = root.toggleAttribute('data-browser-expanded');
      expand.textContent = expanded ? expand.dataset.restore : expand.dataset.expand;
      expand.setAttribute('aria-pressed',String(expanded));
    },{signal});
    root.addEventListener('click', event => {
      const explicit = event.target.closest('[data-open-chat-browser]');
      if (!explicit && !event.target.closest('[data-toggle-chat-browser]')) return;
      event.preventDefault();
      if (explicit && toggle.hidden) {
        dismissed = false;
        check();
      } else if (!toggle.hidden) {
        setOpen(!!explicit || this.hidden, true);
      }
    }, {signal});
    // Discover a browser opened in Telegram or before a reload without fetching any frames.
    const check = async () => {
      if (checking || signal.aborted || document.hidden) return;
      checking = true;
      try {
        const response = await fetch('/browser/state?session_id=' + encodeURIComponent(this.dataset.session), {signal,cache:'no-store',redirect:'error'});
        if (!response.ok) return;
        const {state, scheduled_views: jobs = []} = await response.json();
        if (signal.aborted) return;
        const choices = [];
        if (state === 'agent' || state === 'human') choices.push([this.dataset.session, views.dataset.chat]);
        for (const [index, job] of jobs.entries()) {
          choices.push([job.session, [views.dataset.job, job.name || (jobs.length > 1 ? index + 1 : ''), job.origin].filter(Boolean).join(' · ')]);
        }
        const available = choices.length > 0;
        if (available && !choices.some(([id]) => id === selected)) selected = choices[0][0];
        const signature = JSON.stringify(choices);
        if (views.dataset.choices !== signature) {
          views.replaceChildren(...choices.map(([id,label]) => {
            const button = document.createElement('button');
            button.type = 'button';
            button.dataset.session = id;
            button.textContent = label;
            button.dir = 'auto';
            return button;
          }));
          views.dataset.choices = signature;
        }
        markSelected();
        views.hidden = !jobs.length;
        if (available && !this.hidden) showFrame();
        toggle.hidden = !available;
        if (!available && !this.hidden) setOpen(false, false);
        if (available && !dismissed && this.hidden) setOpen(true, false);
      } catch {} finally { checking = false; }
    };
    const timer = setInterval(check, 5000);
    check();
    const watch = new MutationObserver(() => {
      if (toggle.hidden && root.querySelector('#pending-thinking-bubble [data-browser-tool]')) check();
    });
    watch.observe(root.querySelector('#chat-messages'), {childList:true,subtree:true});
    signal.addEventListener('abort', () => {clearInterval(timer);watch.disconnect();});
  }
  disconnectedCallback() { this.life.abort(); }
});
