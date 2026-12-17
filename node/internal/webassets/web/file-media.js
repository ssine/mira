// Keep the Context Metro UI player unmodified under web/vendor. Only a video
// preview needs its JavaScript or a playback position in local storage.
export async function mountVideo(host, { url, title, identity, signal, onError }) {
  await import('/vendor/metro-player.js');
  // Do not put Node paths, session IDs or stream URLs in the player's history.
  let resumeKey = '';
  if (globalThis.crypto?.subtle) {
    const hash = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(identity));
    resumeKey = btoa(String.fromCharCode(...new Uint8Array(hash)));
  }
  signal.throwIfAborted();
  const player = window.MetroPlayer.create(host, {
    src: url, title, skin: 'bilibili', playMode: 'pause', globalHotkeys: false,
    storagePrefix: 'mira_file_player', resumeKey,
  });
  player.on('error', onError);
  player.video.setAttribute('aria-label', title);
  const labelControls = () => {
    for (const button of host.querySelectorAll('button[data-tip]')) button.setAttribute('aria-label', button.dataset.tip);
  };
  labelControls();
  for (const event of ['play', 'pause', 'ended', 'fullscreenchange', 'webfullscreenchange', 'widescreenchange']) player.on(event, labelControls);
  host.querySelector('.mp-btn-volume').setAttribute('aria-label', '音量');
  host.querySelector('.mp-btn-setting').setAttribute('aria-label', '播放设置');
  // Only seek the second stream when hovering over the progress bar.
  host.querySelector('.mp-preview-video').preload = 'metadata';
  signal.addEventListener('abort', () => player.destroy(), { once: true });
  return player;
}

// Keep only a small bitmap per thumbnail. Drawing (without reading pixels
// back) also works when the authenticated stream uses the other ingress.
function drawThumbnail(source, width, height) {
  const canvas = document.createElement('canvas');
  const scale = Math.min(320 / width, 200 / height);
  canvas.width = Math.max(1, Math.round(width * scale));
  canvas.height = Math.max(1, Math.round(height * scale));
  canvas.getContext('2d').drawImage(source, 0, 0, canvas.width, canvas.height);
  return canvas;
}

// A directory can contain hundreds of videos. Never leave one live decoder
// per entry. Scrolling, hiding a tab or leaving a page cancels pending work.
export function thumbnailQueue(signal) {
  const sources = new WeakMap();
  const pending = new Set();
  const active = new Map();
  const observer = new IntersectionObserver(entries => {
    if (signal.aborted) return;
    for (const { target, isIntersecting } of entries) {
      if (isIntersecting) {
        if (sources.has(target) && !active.has(target)) pending.add(target);
      } else {
        pending.delete(target);
        active.get(target)?.();
      }
    }
    pump();
  }, { rootMargin: '100px 0px' });

  function pump() {
    while (pending.size && active.size < 3) {
      const target = pending.values().next().value;
      pending.delete(target);
      const { kind, url } = sources.get(target);
      const video = kind === 'video';
      const source = document.createElement(video ? 'video' : 'img');
      const timer = setTimeout(() => finish(false), 20000);
      function release() {
        clearTimeout(timer);
        active.delete(target);
        source.onload = source.onerror = source.onloadedmetadata = source.onseeked = null;
        source.removeAttribute('src');
        if (video) source.load();
      }
      function finish(ok) {
        observer.unobserve(target);
        sources.delete(target);
        try {
          const width = video ? source.videoWidth : source.naturalWidth;
          const height = video ? source.videoHeight : source.naturalHeight;
          if (ok && width && height) target.replaceChildren(drawThumbnail(source, width, height));
          else target.textContent = '无缩略图';
        } catch {
          target.textContent = '无缩略图';
        } finally {
          release();
          pump();
        }
      }
      active.set(target, release);
      source.onerror = () => finish(false);
      if (video) {
        source.muted = true;
        source.playsInline = true;
        source.preload = 'metadata';
        source.onloadedmetadata = () => {
          // Skip a possible black opening frame, without seeking far into a large file.
          source.currentTime = Math.min(1, source.duration / 10) || 0;
        };
        source.onseeked = () => finish(true);
      } else {
        source.decoding = 'async';
        source.onload = () => finish(true);
      }
      source.src = url;
    }
  }

  signal.addEventListener('abort', () => {
    observer.disconnect();
    pending.clear();
    for (const release of active.values()) release();
  }, { once: true });
  return (target, kind, url) => {
    sources.set(target, { kind, url });
    observer.observe(target);
  };
}
