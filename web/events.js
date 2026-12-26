// Shared by all tabs of a browser, so they need only one connection to the
// server: browsers allow about six per site.
const ports = [];
let opened = false;
const tell = data => { for (const port of ports) port.postMessage(data); };

const events = new EventSource('/events');
events.onmessage = e => tell(e.data);
events.onopen = () => {
  // Something may have been missed while the connection was gone.
  if (opened) tell('{"kind":"change"}');
  opened = true;
};
onconnect = e => ports.push(e.ports[0]);
