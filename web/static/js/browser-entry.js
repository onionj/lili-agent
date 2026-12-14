// Access the panel from its own origin so Strict login cookies accompany this request.
const enter = document.getElementById('enter-browser');
if (enter) location.replace(enter.href);
