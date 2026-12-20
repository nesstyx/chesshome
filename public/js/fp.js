// /js/fp.js — собирает сигналы устройства раз в сутки для вошедшего пользователя.
// Подключить на главной странице сайта: <script src="/js/fp.js" defer></script>
(async () => {
  try {
    const today = new Date().toISOString().slice(0, 10);
    if (localStorage.getItem('ch_fp_day') === today) return;
    const h = async (s) => [...new Uint8Array(await crypto.subtle.digest('SHA-256', new TextEncoder().encode(s)))]
      .slice(0, 10).map((b) => b.toString(16).padStart(2, '0')).join('');

    let gpu = '';
    try {
      const gl = document.createElement('canvas').getContext('webgl');
      const e = gl.getExtension('WEBGL_debug_renderer_info');
      if (e) gpu = gl.getParameter(e.UNMASKED_VENDOR_WEBGL) + '|' + gl.getParameter(e.UNMASKED_RENDERER_WEBGL);
    } catch {}

    let canvas = '';
    try {
      const c = document.createElement('canvas'); c.width = 240; c.height = 60;
      const x = c.getContext('2d');
      x.textBaseline = 'top'; x.font = '16px Arial'; x.fillStyle = '#f60'; x.fillRect(10, 5, 100, 30);
      x.fillStyle = '#069'; x.fillText('chesshome ♞ Шахматы 123', 4, 20);
      x.strokeStyle = 'rgba(120,20,200,.7)'; x.arc(150, 30, 18, 0, 6.28); x.stroke();
      canvas = await h(c.toDataURL());
    } catch {}

    let audio = '';
    try {
      const ctx = new OfflineAudioContext(1, 5000, 44100), o = ctx.createOscillator(), k = ctx.createDynamicsCompressor();
      o.type = 'triangle'; o.frequency.value = 10000; o.connect(k); k.connect(ctx.destination); o.start(0);
      const d = (await ctx.startRendering()).getChannelData(0); let s = 0;
      for (let i = 4500; i < 5000; i++) s += Math.abs(d[i]);
      audio = await h(String(s));
    } catch {}

    // «железный» отпечаток: видеокарта + экран + ядра + память (переживает переустановку ОС и смену VPN)
    const hw = await h([gpu, screen.width + 'x' + screen.height, devicePixelRatio, screen.colorDepth,
      navigator.hardwareConcurrency, navigator.deviceMemory || '', navigator.maxTouchPoints].join('|'));
    const tzlang = await h(Intl.DateTimeFormat().resolvedOptions().timeZone + '|' + (navigator.languages || []).join(','));

    // id устройства: localStorage + cookie (после чистки браузера/ОС пропадёт — это нормально)
    let dev = localStorage.getItem('ch_dev') || (document.cookie.match(/(?:^|; )ch_dev=([^;]+)/) || [])[1] || crypto.randomUUID();
    localStorage.setItem('ch_dev', dev);
    document.cookie = 'ch_dev=' + dev + ';max-age=63072000;path=/;SameSite=Lax';

    await apiPost('/fp', { dev, hw, gpu: gpu && await h(gpu), canvas, audio, tzlang });
    localStorage.setItem('ch_fp_day', today); // если не вошёл или ошибка — apiPost бросит, повторим при следующей загрузке
  } catch {}
})();