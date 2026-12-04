(() => {
  const compact = window.matchMedia('(max-width: 680px), (pointer: coarse) and (max-width: 960px)');
  const preference = 'lili_sessions_collapsed';
  const chat = () => document.getElementById('chat-window');

  function setOpen(root, open) {
    const sidebar = root.querySelector('#chat-sessions-sidebar');
    const toggle = root.querySelector('#chat-sidebar-toggle');
    sidebar.toggleAttribute('data-closed', !open);
    root.toggleAttribute('data-sidebar-open', open);
    toggle.setAttribute('aria-expanded', String(open));
    if (!open && sidebar.contains(document.activeElement)) toggle.focus({preventScroll: true});
  }

  function updateHeight() {
    const viewport = window.visualViewport;
    const root = document.documentElement;
    if (compact.matches && viewport && viewport.scale === 1 && viewport.height > 0) {
      root.style.setProperty('--chat-viewport-height', Math.round(viewport.height) + 'px');
      root.style.setProperty('--chat-viewport-top', Math.round(viewport.offsetTop) + 'px');
    } else {
      root.style.removeProperty('--chat-viewport-height');
      root.style.removeProperty('--chat-viewport-top');
    }
  }

  function initialize() {
    const root = chat();
    if (!root) return;
    let collapsed = false;
    try {
      collapsed = localStorage.getItem(preference) === 'true';
    } catch {}
    setOpen(root, !compact.matches && !collapsed);
    root.dataset.sidebarReady = 'true';
    updateHeight();
  }

  document.addEventListener('click', event => {
    const root = chat();
    if (!root || !root.contains(event.target) || event.button !== 0 ||
        event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    if (event.target.closest('#chat-sidebar-toggle')) {
      const open = !root.hasAttribute('data-sidebar-open');
      setOpen(root, open);
      if (!compact.matches) {
        try {
          localStorage.setItem(preference, String(!open));
        } catch {}
      }
      return;
    }
    if (compact.matches && event.target.closest('.chat-sidebar-scrim, a[data-session-key]')) {
      setOpen(root, false);
    }
  });

  document.addEventListener('keydown', event => {
    const root = chat();
    if (root && compact.matches && event.key === 'Escape' && root.hasAttribute('data-sidebar-open')) {
      setOpen(root, false);
    }
  });

  document.addEventListener('htmx:afterSwap', () => {
    const root = chat();
    if (root && !root.dataset.sidebarReady) initialize();
  });
  compact.addEventListener('change', initialize);
  window.addEventListener('resize', updateHeight);
  window.visualViewport?.addEventListener('resize', updateHeight);
  window.visualViewport?.addEventListener('scroll', updateHeight);
  initialize();
})();
