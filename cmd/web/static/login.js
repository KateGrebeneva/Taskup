const $ = id => document.getElementById(id);
let mode = 'in';

// Отдельного пароля нет: при первом входе через провайдера аккаунт создаётся сам.
function setMode(next) {
  mode = next;
  const up = mode === 'up';
  $('authTitle').textContent = up ? 'Создаём аккаунт' : 'С возвращением!';
  $('authSub').textContent = up ? 'Выберите сервис. Пароль придумывать не нужно.' : 'Войдите тем же способом, что и раньше.';
  document.querySelectorAll('[data-tab]').forEach(b => b.classList.toggle('on', b.dataset.tab === mode));
  $('switchText').textContent = up ? 'Уже есть аккаунт?' : 'Впервые здесь?';
  $('switch').textContent = up ? 'Войти' : 'Регистрация';
}
// на компьютере обе половины видны сразу (см. login.css), на телефоне это два экрана
function show(next) {
  setMode(next);
  $('welcome').hidden = true;
  $('auth').hidden = false;
}
setMode('in');
// Открыто из мини-аппа: после входа через провайдера вернуться в него, а не на сайт.
if (new URLSearchParams(location.search).get('next') === '/miniapp') {
  document.querySelectorAll('a[href^="/login/start"]').forEach(a => { a.href += '&next=/miniapp'; });
}
document.querySelectorAll('[data-mode]').forEach(b => { b.onclick = () => show(b.dataset.mode); });
document.querySelectorAll('[data-tab]').forEach(b => { b.onclick = () => setMode(b.dataset.tab); });
$('switch').onclick = () => setMode(mode === 'up' ? 'in' : 'up');
$('back').onclick = () => { $('auth').hidden = true; $('welcome').hidden = false; };

$('byCode').onclick = async () => {
  const r = await fetch('/login/code', {method: 'POST'});
  if (!r.ok) return alert('Не удалось получить код');
  const d = await r.json();
  $('code').textContent = d.user_code;
  $('link').href = d.url;
  $('codeBox').hidden = false;
  $('byCode').hidden = true;
  const poll = async () => {
    const s = await (await fetch('/login/code/poll', {method: 'POST'})).json();
    if (s.status === 'ok') location.href = new URLSearchParams(location.search).get('next') === '/miniapp' ? '/miniapp' : '/';
    else if (s.status === 'pending') setTimeout(poll, 5000);
    else $('status').textContent = 'Код истёк. Обновите страницу.';
  };
  setTimeout(poll, 5000);
};
