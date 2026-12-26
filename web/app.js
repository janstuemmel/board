const MAX_PHOTO = 15 * 1024 * 1024;

// The HTML of posts and answers as sent by the server, before anything below
// changes it. Live updates compare it to find what is new.
const source = new WeakMap();
function remember(root) {
  for (const el of root.querySelectorAll('[data-key], .post')) source.set(el, el.outerHTML);
}
remember(document);

// Secret that proves ownership when deleting.
// crypto.randomUUID does not exist on plain http, getRandomValues does.
let token = localStorage.getItem('token');
if (!token) {
  token = Array.from(crypto.getRandomValues(new Uint8Array(16)), b => b.toString(16).padStart(2, '0')).join('');
  localStorage.setItem('token', token);
}

// Name and, if the server has one, admin password
const nameButton = document.getElementById('name');
const nameDialog = document.getElementById('name-dialog');
const nameInput = document.getElementById('name-input');
const nameError = nameDialog.querySelector('.error');
const adminInput = document.getElementById('admin-input'); // null without admins
const getName = () => localStorage.getItem('name') || '';
const getAdmin = () => (adminInput && localStorage.getItem('admin')) || '';

// Things written in this browser, e.g. "post-3" or "answer-7"
const getMine = () => JSON.parse(localStorage.getItem('mine') || '[]');

// Name in the header, edit and delete buttons
function showUser() {
  nameButton.textContent = (getName() || 'Set name') + (getAdmin() ? ' (admin)' : '');
  const mine = getMine();
  for (const el of document.querySelectorAll('[data-own]')) {
    el.hidden = !getAdmin() && !mine.includes(el.dataset.own);
  }
}
function askName() {
  nameInput.value = getName();
  nameError.hidden = true;
  if (adminInput) {
    adminInput.value = getAdmin();
    document.getElementById('admin-details').open = !!getAdmin();
  }
  nameDialog.showModal();
}
nameButton.addEventListener('click', askName);
nameDialog.querySelector('form').addEventListener('submit', async e => {
  e.preventDefault();
  const name = nameInput.value.trim();
  if (!name) {
    nameInput.value = '';
    return;
  }
  const admin = adminInput ? adminInput.value : '';
  if (admin) {
    const data = new FormData();
    data.set('admin', admin);
    try {
      await send('/admin', data);
    } catch (err) {
      nameError.textContent = err.message;
      nameError.hidden = false;
      return;
    }
  }
  localStorage.setItem('name', name);
  if (adminInput) localStorage.setItem('admin', admin);
  showUser();
  nameDialog.close();
});
showUser();
if (!getName()) askName();

async function send(url, data) {
  let res;
  try {
    res = await fetch(url, { method: 'POST', body: data });
  } catch {
    throw new Error('Could not reach the server.');
  }
  if (!res.ok) throw new Error((await res.text()).trim());
  return res;
}

// The links in the header open their form on the front page through the hash,
// e.g. #new; a second click closes it.
for (const [link, id, field] of [['.new-post', 'new', 'title'], ['.search-link', 'search', 'q']]) {
  const form = document.getElementById(id);
  if (!form) continue;
  const focusField = () => {
    if (location.hash === '#' + id) form.elements[field].focus();
  };
  document.querySelector(link).addEventListener('click', e => {
    if (location.hash === '#' + id) {
      e.preventDefault();
      location.hash = '';
    } else if (form.classList.contains('open')) {
      e.preventDefault(); // search results: the field is already there
      form.elements[field].select();
    }
  });
  addEventListener('hashchange', focusField);
  addEventListener('load', focusField); // the form is still hidden before that
}

// Small square JPEG for the front page, so it does not load full photos.
async function makeThumb(photo) {
  const size = 160;
  const img = await createImageBitmap(photo);
  const side = Math.min(img.width, img.height);
  const canvas = document.createElement('canvas');
  canvas.width = canvas.height = size;
  const ctx = canvas.getContext('2d');
  ctx.fillStyle = '#fff'; // behind transparent pictures
  ctx.fillRect(0, 0, size, size);
  ctx.drawImage(img, (img.width - side) / 2, (img.height - side) / 2, side, side, 0, 0, size, size);
  return new Promise(resolve => canvas.toBlob(resolve, 'image/jpeg', 0.8));
}

// Copy buttons on code blocks
const icon = path => `<svg viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="${path}"/></svg>`;
const copyIcon = icon('M5.5 5.5h8v8h-8zM3.5 10.5h-1v-8h8v1');
const doneIcon = icon('M3 8.5l3.5 3.5L13 4.5');

// navigator.clipboard does not exist on plain http, so this uses the old way.
function copyText(text) {
  const area = document.createElement('textarea');
  area.value = text;
  area.readOnly = true;
  area.style.cssText = 'position: fixed; top: 0; opacity: 0';
  document.body.append(area);
  area.select();
  const ok = document.execCommand('copy');
  area.remove();
  return ok;
}

// Fade out texts that are cut off on the front page and offer to show all
function markCut() {
  for (const el of document.querySelectorAll('.preview .text')) {
    const cut = el.scrollHeight > el.clientHeight + 1;
    el.classList.toggle('cut', cut);
    el.nextElementSibling.hidden = !cut && !el.classList.contains('open');
  }
}
function expand(text, open) {
  const button = text.nextElementSibling;
  text.classList.toggle('open', open);
  button.setAttribute('aria-expanded', String(open));
  button.querySelector('span').textContent = open ? 'Show less' : 'Show all';
}
addEventListener('load', markCut);
addEventListener('resize', markCut);

// setup makes the forms and buttons inside root work.
function setup(root) {
  // New posts and answers
  for (const form of root.querySelectorAll('form.create')) {
    const error = form.querySelector('.error');
    const button = form.querySelector('.row > button');
    form.addEventListener('keydown', e => {
      if (e.key === 'Enter' && (e.ctrlKey || e.metaKey) && !button.disabled) form.requestSubmit();
    });
    form.addEventListener('submit', async e => {
      e.preventDefault();
      if (!getName()) return askName();
      error.hidden = true;
      button.disabled = true;
      try {
        const photo = form.elements.photo?.files[0];
        if (photo && photo.size > MAX_PHOTO) throw new Error('The photo is too big (max 15 MB).');
        const data = new FormData(form);
        data.set('name', getName());
        data.set('token', token);
        if (photo) {
          // Without a thumbnail the server uses the full photo.
          const thumb = await makeThumb(photo).catch(() => null);
          if (thumb) data.set('thumb', thumb, 'thumb.jpg');
        }
        const { id } = await (await send(form.getAttribute('action'), data)).json();
        const key = `${form.dataset.kind}-${id}`;
        localStorage.setItem('mine', JSON.stringify([...getMine(), key]));
        form.reset();
        if (form.dataset.kind === 'post') {
          location.href = `/post/${id}`;
        } else {
          // Quick answers stay on the front page.
          if (!form.classList.contains('quick')) location.hash = key;
          location.reload();
        }
      } catch (err) {
        error.textContent = err.message;
        error.hidden = false;
      } finally {
        button.disabled = false;
      }
    });
  }

  // Photo button: shows the chosen photo and can remove it again
  for (const upload of root.querySelectorAll('.upload')) {
    const input = upload.querySelector('input');
    const img = upload.querySelector('img');
    const remove = upload.querySelector('.remove');
    const show = () => {
      const photo = input.files[0];
      if (img.src) URL.revokeObjectURL(img.src);
      if (photo) img.src = URL.createObjectURL(photo);
      else img.removeAttribute('src');
      img.hidden = remove.hidden = !photo;
      upload.querySelector('label svg').toggleAttribute('hidden', !!photo);
      upload.querySelector('span').textContent = photo ? photo.name : 'Add photo';
    };
    input.addEventListener('change', show);
    input.form.addEventListener('reset', () => setTimeout(show)); // the field is empty only after the event
    remove.addEventListener('click', () => {
      input.value = '';
      show();
      input.focus();
    });
    show(); // some browsers keep the photo when reloading
  }

  // Links in posts and answers open in a new tab
  for (const a of root.querySelectorAll('.text a')) a.target = '_blank';

  // Copy buttons
  for (const pre of root.querySelectorAll('.text pre')) {
    const box = document.createElement('div');
    box.className = 'code';
    pre.replaceWith(box);
    const button = document.createElement('button');
    button.type = 'button';
    button.className = 'copy';
    const show = (svg, label) => {
      button.innerHTML = svg;
      button.title = label;
      button.setAttribute('aria-label', label);
    };
    show(copyIcon, 'Copy');
    let timer;
    button.addEventListener('click', () => {
      if (!copyText(pre.textContent.replace(/\n$/, ''))) return alert('Could not copy, please select the text instead.');
      button.focus();
      show(doneIcon, 'Copied');
      clearTimeout(timer);
      timer = setTimeout(show, 1500, copyIcon, 'Copy');
    });
    box.append(pre, button);
  }

  // Long texts on the front page
  for (const button of root.querySelectorAll('.expand')) {
    const text = button.previousElementSibling;
    button.addEventListener('click', () => {
      const open = !text.classList.contains('open');
      expand(text, open);
      markCut();
      if (!open && text.getBoundingClientRect().top < 0) text.scrollIntoView();
    });
  }

  // Older answers on the front page
  for (const button of root.querySelectorAll('.more')) {
    button.addEventListener('click', () => {
      const open = button.getAttribute('aria-expanded') !== 'true';
      button.setAttribute('aria-expanded', String(open));
      button.textContent = open ? 'Show less' : button.dataset.more;
      for (const li of button.closest('.posts > li').querySelectorAll('.older')) li.hidden = !open;
      markCut();
    });
  }

  // Quick answer on the front page
  for (const button of root.querySelectorAll('.quick-toggle')) {
    const form = button.closest('.posts > li').querySelector('.quick');
    button.addEventListener('click', () => {
      form.hidden = !form.hidden;
      button.setAttribute('aria-expanded', String(!form.hidden));
      if (!form.hidden) form.elements.body.focus();
    });
  }

  // Edit own posts and answers
  for (const button of root.querySelectorAll('.edit-toggle')) {
    // The form of the post comes before those of the answers.
    const form = button.closest('.latest > li, .post, .posts > li').querySelector('.edit');
    const text = form.parentElement.querySelector(':scope > .text, :scope > .preview');
    const error = form.querySelector('.error');
    const toggle = open => {
      form.hidden = !open;
      if (text) text.hidden = open;
      if (open) form.elements.body.focus();
    };
    button.addEventListener('click', () => toggle(form.hidden));
    form.querySelector('.cancel').addEventListener('click', () => {
      form.reset();
      error.hidden = true;
      toggle(false);
      refresh(); // updates wait while editing
    });
    form.addEventListener('submit', async e => {
      e.preventDefault();
      const data = new FormData(form);
      data.set('token', token);
      data.set('admin', getAdmin());
      try {
        await send(form.getAttribute('action'), data);
        if (!list) return location.reload();
        error.hidden = true;
        toggle(false);
        refresh();
      } catch (err) {
        error.textContent = err.message;
        error.hidden = false;
      }
    });
  }

  // Pin and delete
  for (const button of root.querySelectorAll('button[data-action]')) {
    button.addEventListener('click', async () => {
      const { action, confirm: question, pinned, next } = button.dataset;
      if (question && !confirm(question)) return;
      const data = new FormData();
      data.set('token', token);
      data.set('admin', getAdmin());
      if (pinned) data.set('pinned', pinned);
      try {
        await send(action, data);
        if (next) location.href = next;
        else if (list && pinned) refresh();
        else location.reload();
      } catch (err) {
        alert(err.message);
      }
    });
  }
}
setup(document);
markCut();

// Live updates: the server only says that something happened, then the page is
// fetched again and the parts that differ are replaced.
const list = document.getElementById('list'); // front page
const answers = document.getElementById('answers'); // post page
const fresh = document.getElementById('fresh');
const keyOf = li => li.dataset.key || 'empty';
const idOf = li => Number(keyOf(li).split('-')[1] || 0);
const parse = async res => new DOMParser().parseFromString(await res.text(), 'text/html');

// Never throw away what someone is writing.
const busy = el => !!el.querySelector('.edit:not([hidden])') || [...el.querySelectorAll('.quick')].some(form => form.elements.body.value || form.elements.photo.files.length);

function replace(old, next) {
  old.replaceWith(next);
  setup(next);
}

function updateCard(li, next) {
  const open = li.querySelector('.more')?.getAttribute('aria-expanded') === 'true';
  const opened = new Set([...li.querySelectorAll('.text.open')].map(el => el.closest('[data-key]').dataset.key));
  // While the post is being edited, only its answers are updated.
  const editing = !li.querySelector(':scope > .edit').hidden;
  const parts = ['.actions'];
  if (!editing) {
    li.className = next.className;
    parts.unshift(':scope > .edit', ':scope > .preview', ':scope > .head'); // the edit button in .head needs the others
  }
  // The quick answer form stays, someone may be typing.
  for (const part of parts) {
    replace(li.querySelector(part), next.querySelector(part));
  }
  const latest = li.querySelector('.latest');
  const complete = sync(latest, next.querySelector('.latest'), updateWhole, true, true);
  latest.hidden = !latest.children.length;
  for (const text of li.querySelectorAll('.content > .text')) {
    if (opened.has(text.closest('[data-key]').dataset.key)) expand(text, true);
  }
  if (open) li.querySelector('.more')?.click();
  li.querySelector('.quick-toggle').setAttribute('aria-expanded', String(!li.querySelector('.quick').hidden));
  if (editing || !complete) return false; // the rest follows later
}

function updateWhole(el, next) {
  if (busy(el)) return false;
  replace(el, next);
}

// sync updates the items of ul; insert also adds and sorts, remove also removes.
// It returns false if something has to wait because it is being edited.
function sync(ul, next, update, insert, remove) {
  const old = new Map([...ul.children].map(li => [keyOf(li), li]));
  const items = [...next.children];
  let complete = true;
  if (remove) {
    const keep = new Set(items.map(keyOf));
    for (const [key, li] of old) {
      if (keep.has(key)) continue;
      if (busy(li)) complete = false;
      else li.remove();
    }
  }
  let place = ul.firstElementChild;
  for (const item of items) {
    const html = item.outerHTML;
    let li = old.get(keyOf(item));
    if (!li) {
      if (!insert) continue;
      remember(item);
      source.set(item, html);
      ul.insertBefore(item, place);
      setup(item);
      item.classList.add('added');
      continue;
    }
    if (insert) {
      if (li === place) place = li.nextElementSibling;
      else ul.insertBefore(li, place);
    }
    if (source.get(li) === html) continue;
    if (update(li, item) === false) {
      complete = false;
      continue;
    }
    if (!li.isConnected) li = item; // replaced as a whole
    source.set(li, html);
  }
  return complete;
}

function updateFront(next, force) {
  const nextList = next.getElementById('list');
  const byAnswer = 'byAnswer' in list.dataset;
  const firstPage = list.dataset.page === '1';
  const known = new Set([...list.children].map(keyOf));
  const newest = Math.max(...[...list.children].map(idOf));
  if (list.querySelector('.empty') || nextList.querySelector('.empty')) force = true;

  // New posts wait behind a button, so the list does not move while reading.
  let waiting = force ? [] : [...nextList.children].filter(li =>
    !known.has(keyOf(li)) && (byAnswer || !firstPage || idOf(li) > newest));
  const mine = getMine();
  if (firstPage && waiting.length && waiting.every(li => mine.includes(keyOf(li)))) {
    force = true; // own posts need no button
    waiting = [];
  }
  const order = (ul, other) => [...ul.children].map(keyOf).filter(key => other.querySelector(`:scope > [data-key="${key}"]`)).join();
  const moved = !force && byAnswer && order(list, nextList) !== order(nextList, list);
  sync(list, nextList, updateCard, force || (!waiting.length && !byAnswer && firstPage), !waiting.length);
  newPosts = firstPage && !byAnswer ? waiting.length : 0;
  newOrder = firstPage && byAnswer && (waiting.length > 0 || moved);

  const pinned = document.getElementById('pinned');
  const nextPinned = next.getElementById('pinned');
  const ul = pinned.querySelector('.posts');
  const nextUl = nextPinned.querySelector('.posts');
  if (ul) {
    sync(ul, nextUl || document.createElement('ul'), updateCard, true, true);
    if (!ul.children.length) pinned.replaceChildren();
  } else if (nextUl) {
    remember(nextUl);
    replace(pinned, nextPinned);
  }
  for (const id of ['list-head', 'pages']) document.getElementById(id).replaceWith(next.getElementById(id));
}

function updatePost(next) {
  // Keep the field someone is typing in where it is.
  const field = document.activeElement?.matches('article textarea') ? document.activeElement : null;
  const top = field?.getBoundingClientRect().top;
  const post = document.querySelector('.post');
  const nextPost = next.querySelector('.post');
  const html = nextPost.outerHTML;
  if (source.get(post) !== html && updateWhole(post, nextPost) !== false) source.set(nextPost, html);
  sync(answers, next.getElementById('answers'), updateWhole, true, true);
  answers.hidden = !answers.children.length;
  if (field?.isConnected) scrollBy({ top: field.getBoundingClientRect().top - top, behavior: 'instant' });
}

async function load(force) {
  if (!list && !answers) return;
  const expected = new Set(newAnswers);
  let res;
  try {
    res = await fetch(location.pathname + location.search);
  } catch {
    return; // the next event tries again
  }
  if (res.status === 404 && answers && !document.querySelector('.notice')) {
    const notice = document.createElement('p');
    notice.className = 'notice';
    notice.textContent = 'This post was deleted.';
    document.querySelector('main').prepend(notice);
  }
  if (!res.ok) return;
  const next = await parse(res);
  pageTitle = next.title;
  if (!unread) document.title = pageTitle;
  if (list) updateFront(next, force);
  else updatePost(next);
  showUser();
  markCut();
  // Answers that are still missing now have been deleted.
  newAnswers = newAnswers.filter(a => !expected.has(a) || findAnswer(a) || !onPage(a));
  showFresh();
}

// One after the other, so an older page never overwrites a newer one.
let queue = Promise.resolve();
function refresh(force = false) {
  queue = queue.then(() => load(force)).catch(console.error);
  return queue;
}

// The button at the top leads to new posts, then to new answers out of view.
let newPosts = 0;
let newOrder = false; // sorted by newest answer, and the order has changed
let newAnswers = []; // events of answers not seen yet

const onPage = a => !!answers || !!document.querySelector(`[data-key="post-${a.post}"]`);
function findAnswer(a) {
  // Pinned posts are on the front page twice.
  const all = [...document.querySelectorAll(`[data-key="answer-${a.id}"]`)];
  return all.find(inView) || all.at(-1);
}
function inView(el) {
  const { top, bottom, height } = el.getBoundingClientRect();
  return height > 0 && bottom > 20 && top < innerHeight - 20;
}
function showFresh() {
  if (!document.hidden) {
    newAnswers = newAnswers.filter(a => {
      const el = findAnswer(a);
      return !el || !inView(el);
    });
  }
  const parts = [];
  const add = (n, what) => { if (n) parts.push(`${n} new ${what}${n > 1 ? 's' : ''}`); };
  add(newPosts, 'post');
  add(newAnswers.length, 'answer');
  if (newOrder && !parts.length) parts.push('Show newest');
  fresh.hidden = !parts.length;
  fresh.textContent = parts.join(' · ');
}
addEventListener('scroll', () => { if (newAnswers.length) showFresh(); }, { passive: true });

fresh.addEventListener('click', async () => {
  if (newPosts || newOrder) {
    await refresh(true);
    // Not to the top of the page, the pinned posts are there.
    document.getElementById('list-head').scrollIntoView();
    showFresh();
    return;
  }
  const answer = newAnswers.shift();
  if (!answer) return;
  const el = findAnswer(answer);
  if (!el) {
    location.href = `/post/${answer.post}#answer-${answer.id}`; // on another page
    return;
  }
  if (el.hidden) el.closest('.posts > li').querySelector('.more').click();
  el.scrollIntoView({ block: 'center' });
  el.classList.remove('added');
  void el.offsetWidth; // restarts the highlight
  el.classList.add('added');
  showFresh();
});

// While the tab is not in use, its title blinks with the latest news.
let pageTitle = document.title;
let unread = 0;
let news = '';
let blink;
function notify(event) {
  unread++;
  news = event.kind === 'post' ? `📝 ${event.author} posted` : `💬 ${event.author} answered`;
  let on = true;
  const show = () => {
    document.title = `(${unread}) ${on ? news : pageTitle}`;
    on = !on;
  };
  clearInterval(blink);
  show();
  if (!matchMedia('(prefers-reduced-motion: reduce)').matches) blink = setInterval(show, 1000);
}
function seen() {
  if (document.hidden) return;
  clearInterval(blink);
  unread = 0;
  document.title = pageTitle;
}
addEventListener('focus', seen);
document.addEventListener('visibilitychange', () => {
  seen();
  if (!document.hidden) refresh(); // hidden tabs do not update
});
// Going back may show an old copy of the page.
addEventListener('pageshow', e => {
  if (e.persisted || performance.getEntriesByType('navigation')[0]?.type === 'back_forward') refresh();
});

let timer;
function onEvent(data) {
  const event = JSON.parse(data);
  const elsewhere = answers && (event.kind === 'post' || (event.kind === 'answer' && location.pathname !== `/post/${event.post}`));
  // The short wait lets this browser note down its own new posts and answers first.
  if (event.kind !== 'change') {
    setTimeout(() => {
      if (getMine().includes(`${event.kind}-${event.id}`)) return;
      if (!document.hasFocus()) notify(event);
      if (event.kind === 'answer' && !elsewhere) newAnswers.push(event);
    }, 300);
  }
  if (document.hidden || elsewhere) return;
  clearTimeout(timer);
  timer = setTimeout(refresh, 300);
}

function listen() {
  let opened = false;
  const events = new EventSource('/events');
  events.onmessage = e => onEvent(e.data);
  events.onopen = () => {
    if (opened) refresh(); // something may have been missed
    opened = true;
  };
}
if (window.SharedWorker) {
  const worker = new SharedWorker('/events.js');
  worker.port.onmessage = e => onEvent(e.data);
  worker.onerror = listen;
} else {
  listen(); // some phones
}
