(() => {
  const selector = 'time[data-local-time]';
  const formatters = new Map();

  function localize(element) {
    const instant = new Date(element.dateTime);
    if (!Number.isFinite(instant.getTime())) return;

    const persian = /^fa(?:[-_]|$)/i.test(document.documentElement.lang);
    const seconds = element.hasAttribute('data-seconds');
    const key = [persian, seconds].join(':');
    if (!formatters.has(key)) {
      formatters.set(key, new Intl.DateTimeFormat(persian ? 'fa-IR' : 'en-CA', {
        calendar: persian ? 'persian' : 'gregory',
        numberingSystem: persian ? 'arabext' : 'latn',
        year: 'numeric',
        month: '2-digit',
        day: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
        ...(seconds ? {second: '2-digit'} : {}),
        hourCycle: 'h23',
      }));
    }

    const formatter = formatters.get(key);
    const parts = Object.fromEntries(formatter.formatToParts(instant)
      .map(({type, value}) => [type, value]));
    const separator = persian ? '/' : '-';
    const date = [parts.year, parts.month, parts.day].join(separator);
    const clock = [parts.hour, parts.minute, ...(seconds ? [parts.second] : [])].join(':');
    element.textContent = date + ' ' + clock;
    element.title = formatter.resolvedOptions().timeZone;
  }

  function localizeAll(root) {
    if (root.matches?.(selector)) localize(root);
    root.querySelectorAll(selector).forEach(localize);
  }

  document.addEventListener('DOMContentLoaded', () => localizeAll(document));
  document.addEventListener('htmx:load', event => localizeAll(event.detail.elt));
})();
