(() => {
  'use strict';
  const body = document.body;
  const coreOrigin = new URL(document.baseURI).origin;
  const status = document.querySelector('#action-result');
  const show = text => { if (status) status.textContent = text; };
  const headers = () => ({'X-Togavsu-Context-Token': body.dataset.context || '', 'X-CSRF-Token': body.dataset.csrf || ''});
  document.addEventListener('htmx:configRequest', e => Object.assign(e.detail.headers, headers()));
  // The provider can't place this call itself: the person finishes it by opening the
  // provider's app. It is a link they click, never opened from script, because this
  // runs after a network call and the browser may block that as a popup. The link
  // opens a new window; without one the frame's own rules block the address.
  const offerCall = result => {
    if (!status) return;
    if (!/^(https|zoomphonecall):/i.test(result.open_url)) { show("The provider's call address isn't valid."); return; }
    const link = document.createElement('a');
    link.href = result.open_url;
    link.target = '_blank';
    link.rel = 'noopener noreferrer';
    link.textContent = 'Open your phone app to call ' + result.to_e164;
    status.replaceChildren(link);
  };
  const consume = result => {
    if (result.needs_matter_picker) { show('Choose a matter before dialing.'); return; }
    if (result.open_url) { offerCall(result); return; }
    if (result.navigate) {
      const target = result.navigate;
      window.parent.postMessage({type: 'togavsu:navigate', page: '/modules/' + encodeURIComponent(target.module) + '/tabs/' + encodeURIComponent(target.tab), params: target.params}, coreOrigin);
      return;
    }
    if (result.dial) {
      window.dispatchEvent(new CustomEvent('phone:dial', {detail: result.dial}));
    } else { show(result.message || (result.ok ? 'Saved.' : JSON.stringify(result))); }
  };
  document.addEventListener('htmx:beforeSwap', e => {
    if (e.detail.xhr.getResponseHeader('Content-Type')?.includes('application/json')) {
      e.detail.shouldSwap = false;
      try { consume(JSON.parse(e.detail.xhr.responseText)); } catch { show('The action returned an unreadable response.'); }
    }
  });
  // The setup bar's and Customize buttons' forms post to the layout handler, which sends
  // the frame back to the screen; they submit as plain forms, never as JSON calls.
  const layoutPath = '/m/phone/layout/';
  const isLayoutForm = form => new URL(form.action, document.baseURI).pathname.startsWith(layoutPath);
  document.addEventListener('submit', async e => {
    const form = e.target;
    if (window.htmx || !(form instanceof HTMLFormElement) || form.method.toLowerCase() === 'get' || isLayoutForm(form)) return;
    e.preventDefault();
    try {
      const response = await fetch(form.action, {method: 'POST', headers: headers(), body: new URLSearchParams(new FormData(form))});
      consume(await response.json());
    } catch { show('The action could not reach Togavsu. Try again.'); }
  });
  document.addEventListener('focusin', async e => {
    const select = e.target;
    if (!(select instanceof HTMLSelectElement) || !select.hasAttribute('data-matter-picker') || select.dataset.loaded) return;
    try {
      const params = new URLSearchParams({context: body.dataset.context || ''});
      if (select.dataset.contact) params.set('contact_id', select.dataset.contact);
      const response = await fetch('/m/phone/api/matters/picker?' + params, {headers: headers()});
      const result = await response.json();
      if (!response.ok) { show(result.message || 'Unable to load matters.'); return; }
      for (const matter of result.data) select.add(new Option(matter.number + ' · ' + matter.name, matter.id));
      select.dataset.loaded = 'true';
    } catch { show('Unable to load matters. Try again.'); }
  });
  const panel = document.querySelector('[data-softphone]');
  const frame = panel?.querySelector('iframe');
  const messages = panel ? JSON.parse(panel.dataset.messages) : {};
  const phoneStatus = panel?.querySelector('[data-phone-status]');
  const dial = command => {
    const providerType = Object.keys(messages).find(key => messages[key] === 'dial');
    if (!frame || !providerType) { show('This provider cannot dial through the embedded phone.'); return; }
    frame.contentWindow.postMessage({...command, type: providerType}, panel.dataset.origin);
  };
  // A click-to-call opens this tab with its intent; dial once the provider is ready.
  let pendingDial = panel?.dataset.dial || '';
  const dialLabel = panel?.dataset.dialLabel || pendingDial;
  window.addEventListener('phone:dial', e => dial(e.detail));
  window.addEventListener('message', e => {
    if (frame && e.source === frame.contentWindow && e.origin === panel.dataset.origin) {
      const type = messages[e.data?.type];
      if (['ready', 'call_started', 'call_ended'].includes(type)) {
        if (phoneStatus) phoneStatus.textContent = {ready:'Phone ready.', call_started:'Call in progress.', call_ended:'Call ended.'}[type];
        if (type === 'ready' && pendingDial) {
          const to_e164 = pendingDial; pendingDial = '';
          if (phoneStatus) phoneStatus.textContent = 'Dialing ' + dialLabel + '.';
          dial({type: 'dial', to_e164});
        }
      }
      return;
    }
    if (e.source !== window.parent || e.origin !== coreOrigin) return;
    if (e.data?.type === 'togavsu:context.token') {
      const token = e.data.token;
      body.dataset.context = token;
      document.querySelectorAll('[name=context]').forEach(input => { input.value = token; });
      // Links (Customize, Done, next pages) and the layout forms' return addresses carry
      // the token in the address; give them the fresh one too.
      const fresh = addr => {
        const u = new URL(addr, document.baseURI);
        if (!u.searchParams.has('context')) return addr;
        u.searchParams.set('context', token);
        return u.pathname + u.search + u.hash;
      };
      document.querySelectorAll('a[href*="context="]').forEach(a => { a.setAttribute('href', fresh(a.getAttribute('href'))); });
      document.querySelectorAll('input[name=back]').forEach(input => { input.value = fresh(input.value); });
    }
  });
})();
