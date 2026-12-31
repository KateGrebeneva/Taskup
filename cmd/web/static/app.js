// Всё содержимое от пользователей вставляется через textContent - защита от XSS.
const $ = id => document.getElementById(id);
const dialog = $('dialog');
let me, project, names = {}, drag = null, snapshot = '';
let view = 'board', selected = new Date(), shown = new Date();
const expanded = new Set(); // карточки с раскрытым описанием

// даты в местном времени в формате ГГГГ-ММ-ДД
const iso = d => d.toLocaleDateString('sv');
const addDays = (d, n) => new Date(d.getFullYear(), d.getMonth(), d.getDate() + n);
const monday = d => addDays(d, -((d.getDay() + 6) % 7));
const fmt = (d, o) => d.toLocaleDateString('ru-RU', o);
const initial = id => (names[id] || id).slice(0, 1).toUpperCase();
const lastColumn = () => project.columns.at(-1)?.id;
const isDone = c => project.columns.length > 1 && c.column_id === lastColumn();
const isLate = c => c.due && c.due < iso(new Date()) && !isDone(c);

function el(tag, props = {}, ...kids) {
  const e = Object.assign(document.createElement(tag), props);
  e.append(...kids.filter(k => k !== null && k !== false));
  return e;
}

async function api(path, method = 'GET', body) {
  const r = await fetch('/api/v1' + path, {
    method, body: body && JSON.stringify(body),
    headers: {'X-Requested-With': 'kanban', 'Content-Type': 'application/json'},
  });
  if (r.status === 401) { location.href = '/login'; throw new Error('401'); }
  const data = await r.json();
  if (!r.ok) throw new Error(data.error);
  return data;
}

// run показывает ошибку пользователю вместо тихого падения
const run = fn => async (...a) => {
  try { await fn(...a); }
  catch (e) { alert({forbidden: 'Недостаточно прав', invalid_request: 'Проверьте введённые данные'}[e.message] || 'Ошибка: ' + e.message); }
};

async function loadNames() {
  for (const id of Object.keys(project.members)) {
    if (!names[id]) names[id] = (await api('/users/' + id).catch(() => ({name: id}))).name;
  }
}

async function loadProjects() {
  const list = await api('/projects');
  $('projects').replaceChildren(...list.map(p =>
    el('div', {className: 'item' + (project?.id === p.id ? ' on' : '')},
      el('button', {className: 'marq', title: p.name, onclick: run(() => open(p.id))}, el('span', {textContent: p.name})))));
  marquee();
  return list;
}

// длинные названия прокручиваются, короткие стоят на месте
function marquee() {
  document.querySelectorAll('.marq').forEach(box => {
    box.classList.remove('run');
    const extra = box.firstElementChild.scrollWidth - box.clientWidth;
    if (extra <= 1) return;
    box.style.setProperty('--shift', `-${extra}px`);
    box.style.setProperty('--time', `${Math.max(3, extra / 30)}s`);
    box.classList.add('run');
  });
}
window.addEventListener('resize', marquee);
document.fonts?.ready.then(marquee);

async function show(p) {
  project = p;
  snapshot = JSON.stringify(p);
  await loadNames();
  render();
}

async function open(id) {
  await show(await api('/projects/' + id));
  history.replaceState(null, '', '#' + id);
  await loadProjects();
}

const change = async (path, method, body) => show(await api(`/projects/${project.id}${path}`, method, body));
const canEdit = () => ['owner', 'editor'].includes(project.members[me.id]);

const query = () => $('search').value.toLowerCase();
const matches = c => (c.title + ' ' + c.labels.join(' ')).toLowerCase().includes(query());

function render() {
  const owner = project.members[me.id] === 'owner';
  $('title').textContent = project.name;
  $('total').textContent = project.cards.length;
  $('overdue').textContent = project.cards.filter(isLate).length;
  $('addColumn').hidden = !canEdit() || view !== 'board';
  $('addTask').hidden = !canEdit() || !project.columns.length;
  $('delProject').hidden = !owner;
  renderMonth();
  renderChecklist();
  view === 'board' ? renderBoard() : renderWeek();
}

function renderBoard() {
  $('period').textContent = fmt(new Date(), {day: 'numeric', month: 'long', year: 'numeric'});
  $('board').replaceChildren(...project.columns.map((col, n) => {
    const all = project.cards.filter(c => c.column_id === col.id);
    const cards = el('div', {className: 'cards'}, ...all.filter(matches).map(c => cardView(c, n)));
    const node = el('section', {className: 'column'},
      el('h3', {title: 'Переименовать или удалить', onclick: () => canEdit() && columnDialog(col)},
        el('span', {textContent: col.title}), el('span', {textContent: all.length})),
      cards,
      canEdit() && el('button', {className: 'add', textContent: '+ Задача', onclick: () => cardDialog({column_id: col.id})}));
    node.ondragover = e => { e.preventDefault(); node.classList.add('over'); };
    node.ondragleave = () => node.classList.remove('over');
    node.ondrop = run(async e => {
      e.preventDefault();
      node.classList.remove('over');
      if (!drag) return;
      const others = [...cards.children].filter(c => c.dataset.id !== drag);
      let pos = others.findIndex(c => e.clientY < c.getBoundingClientRect().top + c.offsetHeight / 2);
      if (pos < 0) pos = all.filter(c => c.id !== drag).length;
      await change('/cards/' + drag, 'PATCH', {column_id: col.id, position: pos});
    });
    return node;
  }));
}

// неделя: задачи по дням срока, перетаскивание меняет срок
function renderWeek() {
  const start = monday(selected);
  $('period').textContent = `${fmt(start, {day: 'numeric', month: 'long'})} - ${fmt(addDays(start, 6), {day: 'numeric', month: 'long', year: 'numeric'})}`;
  $('board').replaceChildren(...[0, 1, 2, 3, 4, 5, 6].map(i => {
    const day = addDays(start, i), key = iso(day);
    const node = el('section', {className: 'column day' + (key === iso(new Date()) ? ' today' : '')},
      el('h3', {}, el('b', {textContent: String(day.getDate()).padStart(2, '0')}), fmt(day, {weekday: 'short'})),
      el('div', {className: 'cards'}, ...project.cards.filter(c => c.due === key && matches(c))
        .map(c => cardView(c, project.columns.findIndex(x => x.id === c.column_id)))),
      canEdit() && project.columns.length > 0 &&
        el('button', {className: 'add', textContent: '+', onclick: () => cardDialog({column_id: project.columns[0].id, due: key})}));
    node.ondragover = e => { e.preventDefault(); node.classList.add('over'); };
    node.ondragleave = () => node.classList.remove('over');
    node.ondrop = run(async e => {
      e.preventDefault();
      node.classList.remove('over');
      if (drag) await change('/cards/' + drag, 'PATCH', {due: key});
    });
    return node;
  }));
}

function renderMonth() {
  const first = new Date(shown.getFullYear(), shown.getMonth(), 1);
  const days = new Date(shown.getFullYear(), shown.getMonth() + 1, 0).getDate();
  const dues = new Set((project?.cards || []).map(c => c.due));
  const week = iso(monday(selected));
  $('monthName').textContent = fmt(first, {month: 'long', year: 'numeric'}).replace(' г.', '');
  const cells = ['Пн', 'Вт', 'Ср', 'Чт', 'Пт', 'Сб', 'Вс'].map(d => el('span', {textContent: d}));
  for (let i = 0; i < (first.getDay() + 6) % 7; i++) cells.push(el('span'));
  for (let n = 1; n <= days; n++) {
    const d = addDays(first, n - 1), key = iso(d);
    cells.push(el('button', {
      textContent: n,
      className: [iso(monday(d)) === week && 'week', key === iso(selected) && 'sel', dues.has(key) && 'due'].filter(Boolean).join(' '),
      onclick: () => { selected = d; setView('week'); },
    }));
  }
  $('month').replaceChildren(...cells);
}

function renderChecklist() {
  const list = project.cards.filter(c => c.due).sort((a, b) => isDone(a) - isDone(b) || a.due.localeCompare(b.due)).slice(0, 5);
  $('checklist').replaceChildren(...(list.length ? list.map(c => el('div', {className: 'item' + (isDone(c) ? ' done' : '')},
    checkbox(c),
    el('button', {textContent: `${c.title} · ${fmt(new Date(c.due + 'T00:00'), {day: 'numeric', month: 'short'})}`, onclick: () => cardDialog(c)})))
    : [el('div', {className: 'item', textContent: 'Задач со сроком пока нет'})]));
}

function setView(v) {
  view = v;
  shown = new Date(selected);
  for (const [id, name] of [['tabBoard', 'board'], ['tabWeek', 'week'], ['viewBoard', 'board'], ['viewWeek', 'week']])
    $(id).classList.toggle('on', v === name);
  for (const id of ['today', 'prevWeek', 'nextWeek']) $(id).hidden = v !== 'week';
  project ? render() : renderMonth();
}

// чекбокс: отметить - в последнюю колонку, снять - в предпоследнюю
function checkbox(c) {
  const box = el('input', {type: 'checkbox', className: 'done-box', checked: isDone(c),
    disabled: !canEdit() || project.columns.length < 2, title: isDone(c) ? 'Вернуть в работу' : 'Отметить выполненной'});
  box.setAttribute('aria-label', `${box.title}: ${c.title}`);
  box.onclick = e => e.stopPropagation();
  box.onchange = run(async () => {
    const target = box.checked ? lastColumn() : project.columns.at(-2).id;
    box.disabled = true;
    try { await change('/cards/' + c.id, 'PATCH', {column_id: target}); }
    catch (e) { render(); throw e; }
  });
  return box;
}

function description(c) {
  const open = expanded.has(c.id);
  const text = el('div', {className: 'desc', textContent: c.description, hidden: !open});
  const btn = el('button', {className: 'more', textContent: open ? 'Свернуть ▴' : 'Описание ▾'});
  btn.setAttribute('aria-expanded', open);
  btn.onclick = e => {
    e.stopPropagation();
    const show = text.hidden;
    show ? expanded.add(c.id) : expanded.delete(c.id);
    text.hidden = !show;
    btn.textContent = show ? 'Свернуть ▴' : 'Описание ▾';
    btn.setAttribute('aria-expanded', show);
  };
  return el('div', {}, btn, text);
}

function cardView(c, column) {
  const node = el('article', {className: 'card ' + (isDone(c) ? 'done' : column % 2 === 0 ? 'peri' : 'lime'), draggable: canEdit(), tabIndex: 0, onclick: () => cardDialog(c)},
    el('div', {className: 'card-head'}, checkbox(c), el('div', {className: 'title', textContent: c.title})),
    c.description && description(c),
    el('div', {className: 'meta'},
      ...c.labels.map(l => el('span', {className: 'tag', textContent: l})),
      c.due && el('span', {className: isLate(c) ? 'late' : '', textContent: fmt(new Date(c.due + 'T00:00'), {day: 'numeric', month: 'short'})}),
      c.files.length > 0 && el('span', {textContent: '📎 ' + c.files.length}),
      c.comments.length > 0 && el('span', {textContent: '💬 ' + c.comments.length})),
    c.assignees.length > 0 && el('div', {className: 'meta'},
      ...c.assignees.map(a => el('span', {className: 'who', title: names[a] || a, textContent: initial(a)}))));
  node.dataset.id = c.id;
  node.ondragstart = e => { drag = c.id; e.dataTransfer.setData('text/plain', c.id); };
  node.ondragend = () => { drag = null; };
  node.onkeydown = e => e.key === 'Enter' && e.target === node && cardDialog(c);
  return node;
}

function modal(...kids) {
  dialog.replaceChildren(...kids, el('div', {className: 'row'}, el('button', {textContent: 'Закрыть', onclick: () => dialog.close()})));
  if (!dialog.open) dialog.showModal();
}

const field = (label, input) => el('div', {}, el('label', {textContent: label}), input);
const button = (text, fn, cls = '') => el('button', {textContent: text, className: cls, onclick: run(fn)});

function cardDialog(c) {
  const title = el('input', {value: c.title || '', placeholder: 'Что нужно сделать?'});
  const desc = el('textarea', {value: c.description || '', rows: 4});
  const due = el('input', {type: 'date', value: c.due || ''});
  const labels = el('input', {value: (c.labels || []).join(', ')});
  const column = el('select', {}, ...project.columns.map(x => el('option', {value: x.id, textContent: x.title})));
  column.value = c.column_id;
  const people = Object.keys(project.members).map(id => {
    const box = el('input', {type: 'checkbox', value: id, checked: c.assignees?.includes(id)});
    return el('label', {className: 'check'}, box, names[id] || id);
  });
  const save = async () => {
    const body = {
      title: title.value, description: desc.value, due: due.value,
      labels: labels.value.split(',').map(s => s.trim()).filter(Boolean),
      assignees: people.map(p => p.firstChild).filter(b => b.checked).map(b => b.value),
    };
    if (column.value !== c.column_id || !c.id) body.column_id = column.value;
    await change(c.id ? '/cards/' + c.id : '/cards', c.id ? 'PATCH' : 'POST', body);
    dialog.close();
  };
  const extra = [];
  if (c.id) {
    const file = el('input', {type: 'file'});
    file.onchange = run(async () => {
      const f = file.files[0];
      if (f.size > 2 << 20) return alert('Файл больше 2 МБ');
      const data = await new Promise(ok => {
        const r = new FileReader();
        r.onload = () => ok(r.result.split(',')[1] || '');
        r.readAsDataURL(f);
      });
      await change(`/cards/${c.id}/attachments`, 'POST', {name: f.name, data});
      cardDialog(project.cards.find(x => x.id === c.id));
    });
    const text = el('input', {placeholder: 'Комментарий'});
    extra.push(
      el('label', {textContent: 'Вложения (до 2 МБ)'}),
      ...c.files.map(f => el('div', {}, el('a', {href: `/api/v1/projects/${project.id}/files/${f.id}`, textContent: f.name}))),
      canEdit() ? file : '',
      el('label', {textContent: 'Обсуждение'}),
      ...c.comments.map(m => el('p', {textContent: `${names[m.author] || m.author}: ${m.text}`})),
      canEdit() ? el('div', {className: 'row'}, text, button('Отправить', async () => {
        await change(`/cards/${c.id}/comments`, 'POST', {text: text.value});
        cardDialog(project.cards.find(x => x.id === c.id));
      })) : '');
  }
  modal(field('Название', title), field('Описание', desc), field('Колонка', column), field('Срок', due),
    field('Метки через запятую', labels), el('label', {textContent: 'Исполнители'}), el('div', {}, ...people), ...extra,
    canEdit() ? el('div', {className: 'row'}, button('Сохранить', save, 'primary'),
      c.id ? button('Удалить задачу', async () => {
        if (confirm('Удалить задачу?')) { await change('/cards/' + c.id, 'DELETE'); dialog.close(); }
      }) : '') : '');
}

function columnDialog(col) {
  const title = el('input', {value: col.title});
  modal(field('Название колонки', title), el('div', {className: 'row'},
    button('Сохранить', async () => { await change('/columns/' + col.id, 'PATCH', {title: title.value}); dialog.close(); }, 'primary'),
    button('Удалить вместе с задачами', async () => {
      if (confirm('Удалить колонку и все её задачи?')) { await change('/columns/' + col.id, 'DELETE'); dialog.close(); }
    })));
}

function membersDialog() {
  const owner = project.members[me.id] === 'owner';
  const id = el('input', {placeholder: 'ID из профиля участника'});
  const role = el('select', {}, el('option', {value: 'editor', textContent: 'Редактор'}),
    el('option', {value: 'viewer', textContent: 'Наблюдатель'}), el('option', {value: 'owner', textContent: 'Владелец'}));
  modal(el('h2', {textContent: 'Участники'}),
    ...Object.entries(project.members).map(([uid, r]) => el('div', {className: 'row'},
      el('span', {textContent: `${names[uid] || uid} · ${r}`}),
      owner && uid !== me.id && button('Убрать', async () => {
        await api(`/projects/${project.id}/members/${uid}`, 'DELETE'); await open(project.id); membersDialog();
      }))),
    owner ? el('div', {}, field('ID пользователя', id), field('Роль', role), el('div', {className: 'row'},
      button('Добавить', async () => {
        await api(`/projects/${project.id}/members`, 'POST', {user_id: id.value.trim(), role: role.value});
        await open(project.id); membersDialog();
      }, 'primary'))) : '');
}

function ask(label, fn) {
  const input = el('input');
  modal(field(label, input), el('div', {className: 'row'},
    button('Создать', async () => { await fn(input.value); dialog.close(); }, 'primary')));
  input.focus();
}

$('newProject').onclick = () => ask('Название проекта', async name => open((await api('/projects', 'POST', {name})).id));
$('addColumn').onclick = () => ask('Название колонки', title => change('/columns', 'POST', {title}));
$('members').onclick = () => project && membersDialog();
$('search').oninput = () => project && render();
$('tabBoard').onclick = $('viewBoard').onclick = () => setView('board');
$('tabWeek').onclick = $('viewWeek').onclick = () => setView('week');
$('addTask').onclick = () => cardDialog({column_id: project.columns[0].id});
$('today').onclick = () => { selected = new Date(); setView('week'); };
$('prevWeek').onclick = () => { selected = addDays(selected, -7); setView('week'); };
$('nextWeek').onclick = () => { selected = addDays(selected, 7); setView('week'); };
const month = n => { shown = new Date(shown.getFullYear(), shown.getMonth() + n, 1); renderMonth(); };
$('prevMonth').onclick = () => month(-1);
$('nextMonth').onclick = () => month(1);

function theme(name) {
  document.documentElement.dataset.theme = name;
  $('dark').classList.toggle('on', name === 'dark');
  $('light').classList.toggle('on', name === 'light');
  try { localStorage.setItem('taskup-theme', name); } catch {}
}
$('dark').onclick = () => theme('dark');
$('light').onclick = () => theme('light');
let saved;
try { saved = localStorage.getItem('taskup-theme'); } catch {}
theme(saved || 'light');
renderMonth();
$('delProject').onclick = run(async () => {
  if (!confirm('Удалить проект целиком?')) return;
  await api('/projects/' + project.id, 'DELETE');
  location.href = '/';
});
$('profile').onclick = () => modal(el('h2', {textContent: me.name}), el('p', {textContent: me.email}),
  field('Ваш ID (отправьте его владельцу проекта)', el('input', {value: me.id, readOnly: true})));

run(async () => {
  me = await api('/users/me');
  names[me.id] = me.name;
  $('profile').textContent = initial(me.id);
  const list = await loadProjects();
  const id = location.hash.slice(1) || list[0]?.id;
  if (id && list.some(p => p.id === id)) await open(id);
  else $('board').append(el('div', {className: 'empty', textContent: 'Создайте первый проект кнопкой «+» в блоке «Проекты».'}));
})();

// совместная работа: подтягиваем изменения других участников
setInterval(async () => {
  if (!project || dialog.open || drag || document.hidden) return;
  const p = await api('/projects/' + project.id).catch(() => null);
  if (p && JSON.stringify(p) !== snapshot) await show(p);
}, 5000);

// ИИ-помощник: выезжающая панель. Запросы идут через сервер.
function toggleAI(open) {
  $('ai').classList.toggle('open', open);
  if (open) $('aiInput').focus();
}
$('aiFab').onclick = $('aiRail').onclick = () => toggleAI(!$('ai').classList.contains('open'));
$('aiClose').onclick = () => toggleAI(false);
document.addEventListener('keydown', e => e.key === 'Escape' && toggleAI(false));
$('chips').onclick = e => {
  if (e.target.tagName !== 'BUTTON') return;
  $('aiInput').value = e.target.textContent;
  $('aiForm').requestSubmit();
};
let asking = false;
$('aiForm').onsubmit = async e => {
  e.preventDefault();
  const input = $('aiInput'), msg = input.value.trim(), log = $('aiLog');
  if (!msg || asking) return;
  asking = true;
  input.value = '';
  const wait = el('p', {className: 'ai-answer typing'}, el('i'), el('i'), el('i'));
  log.append(el('p', {className: 'ai-user', textContent: msg}), wait);
  log.scrollTop = log.scrollHeight;
  try {
    const r = await fetch('/assistant/chat', {method: 'POST', headers: {'Content-Type': 'application/json', 'X-Requested-With': 'kanban'}, body: JSON.stringify({message: msg})});
    const d = await r.json();
    if (!r.ok) throw Error(d.error);
    wait.textContent = d.answer;
  } catch (err) {
    wait.textContent = err.message === 'assistant_not_configured'
      ? 'Помощник пока не настроен: добавьте YANDEX_AI_API_KEY и YANDEX_FOLDER_ID в .env.'
      : 'Не удалось получить ответ. Попробуйте ещё раз.';
  }
  wait.classList.remove('typing');
  asking = false;
  log.scrollTop = log.scrollHeight;
};

// ссылка на бота задаётся переменной TG_BOT_USERNAME
let bot = '';
fetch('/config').then(r => r.json()).then(c => {
  bot = c.bot;
  if (bot) Object.assign($('botLink'), {href: 'https://t.me/' + bot, target: '_blank', rel: 'noopener'});
}).catch(() => {});
$('botLink').onclick = e => {
  if (bot) return;
  e.preventDefault();
  modal(el('h2', {textContent: 'Telegram-бот не подключён'}),
    el('p', {textContent: 'Добавьте в .env строку TG_BOT_USERNAME с именем бота из BotFather (без @) и перезапустите сервис web.'}));
};
