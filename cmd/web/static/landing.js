const items = document.querySelectorAll('[data-reveal]');
if ('IntersectionObserver' in window) {
  const io = new IntersectionObserver(list => list.forEach(e => {
    if (e.isIntersecting) { e.target.classList.add('in'); io.unobserve(e.target); }
  }), {threshold: 0.15});
  items.forEach(i => io.observe(i));
} else items.forEach(i => i.classList.add('in'));

fetch('/config').then(r => r.json()).then(c => {
  if (c.bot) document.querySelectorAll('[data-bot]').forEach(a => { a.href = 'https://t.me/' + c.bot; a.target = '_blank'; a.rel = 'noopener'; });
}).catch(() => {});

const calm = matchMedia('(prefers-reduced-motion: reduce)').matches;

// полоска прокрутки
addEventListener('scroll', () => {
  const max = document.documentElement.scrollHeight - innerHeight;
  document.getElementById('progress').style.transform = `scaleX(${max > 0 ? scrollY / max : 0})`;
}, {passive: true});

// фигуры на первом экране чуть следят за мышью
if (!calm) addEventListener('pointermove', e => {
  const s = document.getElementById('scene').style;
  s.setProperty('--mx', (e.clientX / innerWidth - 0.5).toFixed(3));
  s.setProperty('--my', (e.clientY / innerHeight - 0.5).toFixed(3));
}, {passive: true});

document.querySelectorAll('.bento article').forEach(card => card.onpointermove = e => {
  const r = card.getBoundingClientRect();
  card.style.setProperty('--px', `${e.clientX - r.left}px`);
  card.style.setProperty('--py', `${e.clientY - r.top}px`);
});

// демо-доска: только на странице, ничего не сохраняет
const demo = document.querySelector('.window');
demo.addEventListener('change', e => {
  const box = e.target;
  document.getElementById(box.checked ? 'done' : 'todo').append(box.closest('li'));
  const total = demo.querySelectorAll('li').length, ready = demo.querySelectorAll('#done li').length;
  document.getElementById('score').textContent = `${ready} из ${total}`;
  document.getElementById('fill').style.width = `${ready / total * 100}%`;
  document.getElementById('cheer').textContent = ready === total ? 'Всё решено! Дедлайны сдались.' : '';
  box.focus();
  if (!box.checked || calm) return;
  const at = box.getBoundingClientRect(), base = demo.getBoundingClientRect();
  for (let i = 0; i < 14; i++) {
    const s = document.createElement('i'), a = i / 14 * Math.PI * 2;
    s.className = 'spark';
    s.style.cssText = `left:${at.left - base.left + 6}px;top:${at.top - base.top + 6}px;background:var(--${['lime', 'peri', 'navy'][i % 3]});--x:${Math.cos(a) * 70}px;--y:${Math.sin(a) * 70}px`;
    s.onanimationend = () => s.remove();
    demo.append(s);
  }
});
