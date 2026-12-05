/* Progressive enhancement only: content, navigation and image links work without JS. */
(() => {
  'use strict';
  const toggle = document.querySelector('.menu-toggle');
  const nav = document.querySelector('#primary-nav');
  const mobile = window.matchMedia('(max-width: 800px)');

  if (toggle && nav) {
    document.documentElement.classList.add('has-js');
    toggle.hidden = false;
    const closeMenu = (restoreFocus = false) => {
      nav.classList.remove('is-open');
      toggle.setAttribute('aria-expanded', 'false');
      toggle.setAttribute('aria-label', 'Open navigation');
      if (restoreFocus) toggle.focus();
    };
    toggle.addEventListener('click', () => {
      const open = toggle.getAttribute('aria-expanded') !== 'true';
      toggle.setAttribute('aria-expanded', String(open));
      toggle.setAttribute('aria-label', open ? 'Close navigation' : 'Open navigation');
      nav.classList.toggle('is-open', open);
    });
    nav.addEventListener('click', event => {
      if (event.target.closest('a')) closeMenu();
    });
    document.addEventListener('click', event => {
      if (mobile.matches && !event.target.closest('.header-inner')) closeMenu();
    });
    document.addEventListener('keydown', event => {
      if (event.key === 'Escape' && nav.classList.contains('is-open')) closeMenu(true);
    });
    mobile.addEventListener('change', () => closeMenu());
  }

  // A quiet location cue, not an animated scroll effect.
  if ('IntersectionObserver' in window) {
    const links = [...document.querySelectorAll('#primary-nav a[href^="#"]')];
    const observer = new IntersectionObserver(entries => {
      entries.forEach(entry => {
        if (!entry.isIntersecting) return;
        links.forEach(link => {
          if (link.getAttribute('href') === '#' + entry.target.id) link.setAttribute('aria-current', 'location');
          else link.removeAttribute('aria-current');
        });
      });
    }, { rootMargin: '-15% 0px -65% 0px', threshold: 0 });
    links.forEach(link => {
      const section = document.querySelector(link.getAttribute('href'));
      if (section) observer.observe(section);
    });
  }

  const dialog = document.querySelector('#image-dialog');
  if (!dialog || typeof dialog.showModal !== 'function') return;
  const image = document.querySelector('#dialog-image');
  const original = document.querySelector('#dialog-original');
  const viewport = dialog.querySelector('.dialog-viewport');

  document.querySelectorAll('[data-image]').forEach(link => {
    link.addEventListener('click', event => {
      if (event.ctrlKey || event.metaKey || event.altKey || event.shiftKey || event.button !== 0) return;
      event.preventDefault();
      image.src = link.getAttribute('href');
      image.alt = link.querySelector('img')?.alt || link.dataset.description;
      image.dataset.kind = link.dataset.kind;
      original.href = link.getAttribute('href');
      document.querySelector('#dialog-title').textContent = link.dataset.title;
      document.querySelector('#dialog-description').textContent = link.dataset.description;
      document.body.classList.add('modal-open');
      dialog.showModal();
      viewport.scrollTo(0, 0);
    });
  });
  dialog.querySelector('.dialog-close').addEventListener('click', () => dialog.close());
  dialog.addEventListener('close', () => document.body.classList.remove('modal-open'));
  dialog.addEventListener('click', event => {
    if (event.target === dialog) dialog.close();
  });
})();
