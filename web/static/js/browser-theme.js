(() => {
  const root = document.documentElement;
  const apply = theme => {
    root.dataset.theme = theme === 'whiteboard-light' ? theme : 'whiteboard-dark';
  };

  const panel = window.frameElement?.ownerDocument.documentElement;
  if (panel) {
    const sync = () => apply(panel.dataset.theme);
    const observer = new MutationObserver(sync);
    function watch() {
      observer.observe(panel, { attributes: true, attributeFilter: ['data-theme'] });
      sync();
    }
    watch();
    window.addEventListener('pagehide', () => observer.disconnect());
    window.addEventListener('pageshow', event => { if (event.persisted) watch(); });
    return;
  }

  function syncSavedTheme() {
    try { apply(localStorage.getItem('lili_theme')); } catch { apply(null); }
  }
  syncSavedTheme();
  window.addEventListener('storage', event => {
    if (event.key === 'lili_theme' || event.key === null) syncSavedTheme();
  });
  window.addEventListener('pageshow', event => { if (event.persisted) syncSavedTheme(); });
})();
