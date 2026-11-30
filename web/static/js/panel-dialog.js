(() => {
  function show(message, confirm) {
    const dialog = document.getElementById('panel-dialog');
    if (!dialog || dialog.open) return Promise.resolve(false);

    const title = dialog.querySelector('h2');
    const cancel = dialog.querySelector('[value="cancel"]');
    const submit = dialog.querySelector('[value="confirm"]');
    title.textContent = confirm ? title.dataset.confirmTitle : title.dataset.noticeTitle;
    dialog.querySelector('p').textContent = message;
    cancel.hidden = !confirm;
    submit.textContent = confirm ? submit.dataset.confirmLabel : submit.dataset.noticeLabel;
    submit.classList.toggle('btn-danger', confirm);
    submit.classList.toggle('btn-primary', !confirm);

    return new Promise(resolve => {
      dialog.returnValue = 'cancel';
      dialog.addEventListener('close', () => resolve(dialog.returnValue === 'confirm'), {once: true});
      dialog.showModal();
      (confirm ? cancel : submit).focus();
    });
  }

  window.LiliDialog = {
    confirm: message => show(message, true),
    notice: message => show(message, false),
  };

  document.addEventListener('htmx:confirm', async event => {
    if (!event.detail.question) return;
    event.preventDefault();
    if (await show(event.detail.question, true) && event.detail.elt.isConnected) {
      event.detail.issueRequest(true);
    }
  });
})();
