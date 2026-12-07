(function () {
  'use strict';

  var state = {
    sources: [],
    source: '',
    categories: [],
    category: '',
    items: [],
    page: 1,
    hasMore: false,
    query: '',
    loading: false,
    token: '',
    detail: null,
    plan: null,
    playerVideo: null,
    sequence: Date.now() % 1000000000,
  };

  var view = document.getElementById('view');
  var toastTimer = null;
  var pollTimer = null;

  function stopPoll() {
    if (pollTimer) {
      clearInterval(pollTimer);
      pollTimer = null;
    }
  }

  function el(tag, className, text) {
    var node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined) node.textContent = text;
    return node;
  }

  function toast(message) {
    var box = document.getElementById('toast');
    box.textContent = message;
    box.hidden = false;
    if (toastTimer) clearTimeout(toastTimer);
    toastTimer = setTimeout(function () {
      box.hidden = true;
    }, 2600);
  }

  function persistToken(value) {
    state.token = value;
    try {
      localStorage.setItem('zgj_web_token', value);
    } catch (_) {}
    if (value) {
      document.cookie =
        'zgj_web_token=' + encodeURIComponent(value) + '; path=/; max-age=31536000';
    }
  }

  function askToken() {
    var modal = document.getElementById('tokenModal');
    modal.hidden = false;
    var input = document.getElementById('tokenInput');
    input.focus();
  }

  document.getElementById('tokenSubmit').addEventListener('click', function () {
    var value = document.getElementById('tokenInput').value.trim();
    if (!value) return;
    persistToken(value);
    document.getElementById('tokenModal').hidden = true;
    location.reload();
  });

  document.getElementById('tokenInput').addEventListener('keydown', function (event) {
    if (event.key === 'Enter') document.getElementById('tokenSubmit').click();
  });

  function api(payload) {
    var headers = { 'Content-Type': 'application/json' };
    if (state.token) headers['X-Web-Token'] = state.token;
    return fetch('/api/invoke', {
      method: 'POST',
      headers: headers,
      body: JSON.stringify(payload),
    }).then(function (response) {
      if (response.status === 401) {
        askToken();
        throw new Error('需要访问口令');
      }
      return response.json();
    }).then(function (body) {
      if (!body || body.ok !== true) {
        throw new Error((body && body.error) || '读取失败，请重试');
      }
      return body.data;
    });
  }

  // ---------- 本机记录：播放进度与搜索历史（只存在浏览器里） ----------
  var PROGRESS_KEY = 'zgj_progress_v1';
  var SEARCH_KEY = 'zgj_search_v1';

  function readJSON(key, fallback) {
    try {
      var raw = localStorage.getItem(key);
      if (!raw) return fallback;
      var value = JSON.parse(raw);
      return value == null ? fallback : value;
    } catch (_) {
      return fallback;
    }
  }

  function writeJSON(key, value) {
    try {
      localStorage.setItem(key, JSON.stringify(value));
    } catch (_) {}
  }

  function progressList() {
    var all = readJSON(PROGRESS_KEY, {});
    var list = [];
    Object.keys(all).forEach(function (key) {
      var item = all[key];
      if (!item || !item.id || !(item.updated > 0)) return;
      list.push(item);
    });
    list.sort(function (a, b) {
      return b.updated - a.updated;
    });
    return list;
  }

  function progressOf(dramaId) {
    var all = readJSON(PROGRESS_KEY, {});
    return all[dramaId] || null;
  }

  function saveProgress(item) {
    var all = readJSON(PROGRESS_KEY, {});
    all[item.id] = item;
    var keys = Object.keys(all);
    if (keys.length > 40) {
      keys.sort(function (a, b) {
        return (all[a].updated || 0) - (all[b].updated || 0);
      });
      keys.slice(0, keys.length - 40).forEach(function (key) {
        delete all[key];
      });
    }
    writeJSON(PROGRESS_KEY, all);
  }

  function searchHistory() {
    var list = readJSON(SEARCH_KEY, []);
    return Array.isArray(list) ? list : [];
  }

  function rememberSearch(query) {
    var text = (query || '').trim();
    if (!text) return;
    var list = searchHistory().filter(function (item) {
      return item !== text;
    });
    list.unshift(text);
    writeJSON(SEARCH_KEY, list.slice(0, 10));
  }

  function formatDuration(seconds) {
    var value = Math.max(0, Math.floor(seconds || 0));
    var minute = Math.floor(value / 60);
    var second = value % 60;
    return minute + ':' + (second < 10 ? '0' + second : second);
  }

  function formatSize(bytes) {
    var value = bytes || 0;
    if (value >= 1073741824) return (value / 1073741824).toFixed(1) + ' GB';
    if (value >= 1048576) return (value / 1048576).toFixed(0) + ' MB';
    return Math.max(0, Math.round(value / 1024)) + ' KB';
  }

  // 播放端能不能直接解 HEVC：iPhone/iPad/macOS Safari 可以，Android Chrome 大多不行。
  // 能解的话电脑只做解密重封装，手机拿到的是 1080p 原画，准备时间零点几秒。
  var HEVC_OK = (function () {
    try {
      var probe = document.createElement('video');
      if (!probe.canPlayType) return false;
      var result = probe.canPlayType('video/mp4; codecs="hvc1.1.6.L120.90"');
      return result === 'probably' || result === 'maybe';
    } catch (_) {
      return false;
    }
  })();

  function coverURL(drama) {
    var params = new URLSearchParams();
    params.set('id', drama.id || '');
    params.set('source', drama.source || state.source);
    if (drama.sourceId) params.set('sourceId', drama.sourceId);
    if (drama.cover) params.set('cover', drama.cover);
    if (drama.title) params.set('title', drama.title);
    if (state.token) params.set('token', state.token);
    return '/api/cover?' + params.toString();
  }

  function streamURL(url) {
    if (!url) return '';
    var mapped = url.replace(
      /^https?:\/\/(127\.0\.0\.1|localhost|\[::1\])(:\d+)?\//i,
      '/api/stream/'
    );
    if (state.token && mapped.indexOf('/api/stream/') === 0) {
      mapped += (mapped.indexOf('?') >= 0 ? '&' : '?') + 'token=' + encodeURIComponent(state.token);
    }
    return mapped;
  }

  function episodeLabel(chapter, index) {
    var raw = chapter && chapter.currentEpisode;
    var text = '';
    if (typeof raw === 'string') text = raw;
    else if (typeof raw === 'number') text = String(raw);
    else if (raw && typeof raw === 'object') text = String(raw);
    text = (text || '').trim();
    if (text && /^\d+$/.test(text)) return '第' + text + '集';
    if (text) return text;
    return String(index);
  }

  function poster(drama, onClick) {
    var wrap = el('div', 'poster');
    var img = document.createElement('img');
    img.loading = 'lazy';
    img.referrerPolicy = 'no-referrer';
    img.src = coverURL(drama);
    img.alt = drama.title || '';
    img.addEventListener('error', function () {
      img.remove();
      var fallback = el('div', 'fallback', drama.title || '暂无封面');
      wrap.appendChild(fallback);
    });
    wrap.appendChild(img);
    if (drama.episodes > 0) wrap.appendChild(el('div', 'badge', drama.episodes + ' 集'));
    if (drama.vip) wrap.appendChild(el('div', 'vip', 'VIP'));
    if (onClick) wrap.addEventListener('click', onClick);
    return wrap;
  }

  function renderSources() {
    var box = document.getElementById('sources');
    box.innerHTML = '';
    state.sources.forEach(function (item) {
      var chip = el('button', 'chip' + (item.id === state.source ? ' active' : ''), item.name);
      chip.addEventListener('click', function () {
        if (state.source === item.id) return;
        state.source = item.id;
        state.category = '';
        state.query = '';
        state.page = 1;
        state.items = [];
        state.categories = [];
        renderSources();
        location.hash = '#/';
        loadCatalog(true);
      });
      box.appendChild(chip);
    });
  }

  function loadCategories() {
    if (state.query) {
      state.categories = [];
      return Promise.resolve();
    }
    return api({ action: 'categories', source: state.source, force: false })
      .then(function (data) {
        state.categories = (data && data.items) || [];
      })
      .catch(function () {
        state.categories = [];
      });
  }

  function loadCatalog(reset) {
    if (state.loading) return;
    state.loading = true;
    if (reset) {
      state.page = 1;
      state.items = [];
      renderList();
    }
    var payload = {
      action: 'catalog',
      source: state.source,
      category: state.category,
      page: state.page,
      query: state.query,
    };
    api(payload)
      .then(function (data) {
        var items = (data && data.items) || [];
        state.items = state.items.concat(items);
        state.hasMore = !!(data && data.hasMore);
        if (data && data.warning) toast(data.warning);
        renderList();
      })
      .catch(function (error) {
        view.innerHTML = '';
        view.appendChild(el('div', 'center', error.message || '剧库读取失败'));
        var retry = el('button', 'button primary', '重试');
        retry.addEventListener('click', function () {
          loadCatalog(true);
        });
        view.appendChild(retry);
      })
      .then(function () {
        state.loading = false;
      });
  }

  // 首页「继续观看」：按上次播到哪一集，横向滑动直达。
  function renderContinueWatching() {
    var list = progressList().slice(0, 8);
    if (list.length === 0) return;
    var box = el('div', 'continue');
    var head = el('div', 'section-head');
    head.appendChild(el('strong', '', '继续观看'));
    var clear = el('button', 'link', '清空记录');
    clear.addEventListener('click', function () {
      writeJSON(PROGRESS_KEY, {});
      if (box.parentNode) box.parentNode.removeChild(box);
    });
    head.appendChild(clear);
    box.appendChild(head);
    var row = el('div', 'continue-row');
    list.forEach(function (item) {
      var card = el('div', 'continue-card');
      var img = document.createElement('img');
      img.loading = 'lazy';
      img.alt = item.title || '';
      img.src = coverURL({
        id: item.id,
        source: item.source,
        cover: item.cover,
        title: item.title,
      });
      card.appendChild(img);
      var bar = el('div', 'continue-bar');
      var fill = el('span', 'continue-fill');
      var ratio = item.duration > 0 ? Math.min(1, item.time / item.duration) : 0;
      fill.style.width = Math.round(ratio * 100) + '%';
      bar.appendChild(fill);
      card.appendChild(bar);
      card.appendChild(el('div', 'continue-title', item.title || '未命名'));
      card.appendChild(
        el('div', 'continue-meta', '第 ' + (item.index + 1) + ' 集 · ' + formatDuration(item.time))
      );
      card.addEventListener('click', function () {
        location.hash =
          '#/play?source=' +
          encodeURIComponent(item.source || state.source) +
          '&id=' +
          encodeURIComponent(item.id) +
          '&index=' +
          item.index;
      });
      row.appendChild(card);
    });
    box.appendChild(row);
    view.appendChild(box);
  }

  function renderList() {
    view.innerHTML = '';
    if (!state.query && !state.category) renderContinueWatching();
    if (!state.query) {
      var quick = el('div', 'quick-boards');
      view.appendChild(quick);
      renderQuickBoards(quick);
      var filters = el('div', 'filters');
      var all = el('button', 'chip' + (state.category === '' ? ' active' : ''), '全部');
      all.addEventListener('click', function () {
        state.category = '';
        loadCatalog(true);
      });
      filters.appendChild(all);
      state.categories.forEach(function (item) {
        var chip = el(
          'button',
          'chip' + (item.id === state.category ? ' active' : ''),
          item.name
        );
        chip.addEventListener('click', function () {
          state.category = item.id;
          loadCatalog(true);
        });
        filters.appendChild(chip);
      });
      view.appendChild(filters);
    } else {
      view.appendChild(el('div', 'meta', '搜索「' + state.query + '」的结果'));
    }

    if (state.items.length === 0) {
      if (state.loading) view.appendChild(el('div', 'center', '正在读取剧库…'));
      else view.appendChild(el('div', 'center', '没有找到内容'));
      return;
    }

    var grid = el('div', 'grid');
    state.items.forEach(function (drama) {
      var card = el('div', 'card');
      card.appendChild(
        poster(drama, function () {
          location.hash = '#/detail?source=' + encodeURIComponent(drama.source || state.source) + '&id=' + encodeURIComponent(drama.id);
        })
      );
      card.appendChild(el('div', 'title', drama.title || '未命名'));
      grid.appendChild(card);
    });
    view.appendChild(grid);

    var more = el('div', 'center');
    if (state.loading) {
      more.appendChild(el('span', '', '正在加载…'));
    } else if (state.hasMore) {
      var button = el('button', 'button', '加载更多');
      button.addEventListener('click', function () {
        state.page += 1;
        loadCatalog(false);
      });
      more.appendChild(button);
    } else {
      more.appendChild(el('span', '', '已经到底了'));
    }
    view.appendChild(more);
  }

  function openDetail(source, id) {
    view.innerHTML = '';
    view.appendChild(el('div', 'center', '正在读取剧集详情…'));
    var cached = null;
    state.items.forEach(function (item) {
      if (item.id === id) cached = item;
    });
    var drama = cached || { id: id, source: source, title: '', cover: '', sourceId: '' };
    return api({ action: 'detail', drama: drama })
      .then(function (data) {
        state.detail = { drama: data.drama || drama, chapters: data.chapters || [] };
        renderDetail();
      })
      .catch(function (error) {
        view.innerHTML = '';
        view.appendChild(el('div', 'center', error.message || '详情读取失败'));
        var retry = el('button', 'button primary', '重试');
        retry.addEventListener('click', function () {
          openDetail(source, id);
        });
        view.appendChild(retry);
      });
  }

  function renderDetail() {
    var entry = state.detail;
    if (!entry) return;
    var drama = entry.drama;
    view.innerHTML = '';

    var wrap = el('div', 'detail');
    wrap.appendChild(poster(drama));
    var body = el('div', 'detail-body');
    body.appendChild(el('h1', '', drama.title || '未命名'));
    var bits = [];
    if (drama.episodes) bits.push('共 ' + drama.episodes + ' 集');
    if (drama.category) bits.push(drama.category);
    if (drama.releaseStatus) bits.push(drama.releaseStatus);
    if (drama.heat) bits.push('热度 ' + drama.heat);
    body.appendChild(el('div', 'meta', bits.join(' · ')));
    var record = progressOf(drama.id);
    if (record) {
      var resume = el(
        'button',
        'button primary resume',
        '继续播放 第 ' + (record.index + 1) + ' 集 · ' + formatDuration(record.time)
      );
      resume.addEventListener('click', function () {
        location.hash =
          '#/play?source=' +
          encodeURIComponent(drama.source || state.source) +
          '&id=' +
          encodeURIComponent(drama.id) +
          '&index=' +
          record.index;
      });
      body.appendChild(resume);
    }
    if (entry.chapters.length > 1) {
      var cacheAll = el('button', 'button cache-all', '缓存整部 · ' + entry.chapters.length + ' 集');
      cacheAll.addEventListener('click', function () {
        if (cacheAll.disabled) return;
        var total = entry.chapters.length;
        var estimate = Math.max(1, Math.round(total * 0.25));
        if (!window.confirm('将把 ' + total + ' 集缓存到电脑，约 ' + estimate + ' GB。\n缓存后可直接在本机观看，继续？')) {
          return;
        }
        cacheAll.disabled = true;
        cacheAll.textContent = '正在加入下载队列…';
        var entries = [];
        entry.chapters.forEach(function (chapter, position) {
          entries.push({ chapter: chapter, index: position + 1 });
        });
        fetch('/api/downloads', {
          method: 'POST',
          headers: authHeaders(),
          body: JSON.stringify({ drama: drama, entries: entries }),
        })
          .then(function (response) {
            return response.json();
          })
          .then(function (body) {
            if (!body || body.ok !== true) throw new Error('加入下载队列失败');
            var added = (body.data && body.data.added) || 0;
            toast('已加入下载队列：' + added + ' 集，可在「本机」查看进度');
            cacheAll.textContent = '已加入队列（' + total + ' 集）';
          })
          .catch(function (error) {
            toast(error.message || '加入下载队列失败');
            cacheAll.disabled = false;
            cacheAll.textContent = '缓存整部 · ' + total + ' 集';
          });
      });
      body.appendChild(cacheAll);
    }
    if (drama.description) {
      var desc = el('div', 'desc clamp', drama.description);
      body.appendChild(desc);
      if ((drama.description || '').length > 90) {
        var toggle = el('button', 'link', '展开简介');
        toggle.addEventListener('click', function () {
          var clamped = desc.classList.toggle('clamp');
          toggle.textContent = clamped ? '展开简介' : '收起简介';
        });
        body.appendChild(toggle);
      }
    }
    wrap.appendChild(body);
    view.appendChild(wrap);

    if (entry.chapters.length === 0) {
      view.appendChild(el('div', 'center', '该剧暂时没有可播放的分集'));
      return;
    }

    var grid = el('div', 'episodes');
    var buttons = {};
    entry.chapters.forEach(function (chapter, index) {
      var button = el('button', 'episode', episodeLabel(chapter, index + 1));
      buttons[index + 1] = button;
      button.addEventListener('click', function () {
        location.hash =
          '#/play?source=' +
          encodeURIComponent(drama.source || state.source) +
          '&id=' +
          encodeURIComponent(drama.id) +
          '&index=' +
          index;
      });
      grid.appendChild(button);
    });
    var tip = el('div', 'meta', '选择分集开始播放');
    view.appendChild(tip);
    view.appendChild(grid);
    markReadyEpisodes(drama, buttons, tip);
    renderSeries(drama);
  }

  // 从剧名里抽出系列名：「大唐憨婿之我姐姐是太子妃第四季」→「大唐憨婿」
  function seriesKeyword(title) {
    var text = (title || '').trim();
    if (!text) return '';
    text = text.replace(/[（(][^)）]*[)）]/g, '').trim();
    text = text.replace(/第[一二三四五六七八九十百千零两0-9]+[季部集篇]/g, '').trim();
    var index = text.indexOf('之');
    if (index >= 2) text = text.slice(0, index);
    return text.trim();
  }

  // 同系列关联：用系列名回源搜索，列出其他季/篇。
  function renderSeries(drama) {
    var entry = state.detail;
    if (!entry || entry.chapters.length === 0) return;
    var keyword = seriesKeyword(drama.title);
    if (keyword.length < 2) return;
    var box = el('div', 'series');
    view.appendChild(box);
    var source = drama.source || state.source;
    var done = false;
    var timer = setTimeout(function () {
      if (!done && box.parentNode) box.parentNode.removeChild(box);
    }, 9000);
    var run = function (query) {
      return api({ action: 'catalog', source: source, query: query, page: 1 }).then(function (data) {
        var items = (data && data.items) || [];
        return items.filter(function (item) {
          return item.id !== drama.id && (item.title || '').indexOf(query) >= 0;
        });
      });
    };
    run(keyword)
      .then(function (related) {
        // 命中太少就退一步用更短的关键词再试一次
        if (related.length > 0 || keyword.length <= 4) return related;
        return run(keyword.slice(0, 4));
      })
      .then(function (related) {
        done = true;
        clearTimeout(timer);
        if (!related || related.length === 0) {
          if (box.parentNode) box.parentNode.removeChild(box);
          return;
        }
        box.innerHTML = '';
        var head = el('div', 'section-head');
        head.appendChild(el('strong', '', '同系列 ' + related.length + ' 部'));
        box.appendChild(head);
        var row = el('div', 'continue-row');
        related.slice(0, 12).forEach(function (item) {
          var card = el('div', 'series-card');
          var img = document.createElement('img');
          img.loading = 'lazy';
          img.alt = item.title || '';
          img.src = coverURL(item);
          card.appendChild(img);
          card.appendChild(el('div', 'series-title', item.title || '未命名'));
          card.appendChild(
            el('div', 'series-meta', item.episodes ? '共 ' + item.episodes + ' 集' : '')
          );
          card.addEventListener('click', function () {
            location.hash =
              '#/detail?source=' +
              encodeURIComponent(item.source || source) +
              '&id=' +
              encodeURIComponent(item.id);
          });
          row.appendChild(card);
        });
        box.appendChild(row);
      })
      .catch(function () {
        done = true;
        clearTimeout(timer);
        if (box.parentNode) box.parentNode.removeChild(box);
      });
  }

  // 标注本机已加载的分集：点开即播，无需再等本机下载。
  function markReadyEpisodes(drama, buttons, tip) {
    fetch('/api/ready?drama=' + encodeURIComponent(drama.id), { headers: authHeaders() })
      .then(function (response) {
        return response.json();
      })
      .then(function (body) {
        var items = (body && body.data && body.data.items) || [];
        if (items.length === 0) return;
        var hit = 0;
        items.forEach(function (item) {
          var button = buttons[item.index];
          if (!button) return;
          button.classList.add('ready');
          button.title = item.transcode ? '本机已加载（高清）· 播放时自动转码' : '本机已加载 · 直接播放';
          hit += 1;
        });
        if (hit > 0 && tip) {
          tip.textContent = '选择分集开始播放 · 加亮的 ' + hit + ' 集已在本机，点开即播';
        }
      })
      .catch(function () {});
  }

  var hls = null;

  function destroyPlayer() {
    state.playerVideo = null;
    if (hls) {
      try {
        hls.destroy();
      } catch (_) {}
      hls = null;
    }
    var existing = document.getElementById('video');
    if (!existing) return;
    try {
      existing.pause();
      // 关键：播放中的 video 被移出 DOM 时，浏览器会自动转成画中画，
      // 导致上一集的小窗残留、页面布局错乱。必须先显式退出。
      if (document.pictureInPictureElement) {
        var exit = document.exitPictureInPicture();
        if (exit && exit.catch) exit.catch(function () {});
      }
      existing.disablePictureInPicture = true;
      existing.removeAttribute('src');
      existing.load();
    } catch (_) {}
    if (existing.parentNode) existing.parentNode.removeChild(existing);
  }

  function authHeaders() {
    var headers = { 'Content-Type': 'application/json' };
    if (state.token) headers['X-Web-Token'] = state.token;
    return headers;
  }

  // 网页端播放：先由本机把整集下载落盘，下完再读本地成品；失败才退回边下边播。
  function requestMedia(index, quality, route, fallback) {
    var entry = state.detail;
    if (!entry) return Promise.reject(new Error('剧集信息已失效'));
    var drama = entry.drama;
    var chapter = entry.chapters[index];
    return fetch('/api/media', {
      method: 'POST',
      headers: authHeaders(),
      body: JSON.stringify({
        drama: drama,
        chapter: chapter,
        index: index + 1,
        quality: quality || 0,
        webRoute: route || 0,
        webFallback: fallback === true,
        hevc: HEVC_OK,
      }),
    }).then(function (response) {
      if (response.status === 401) {
        askToken();
        throw new Error('需要访问口令');
      }
      return response.json();
    }).then(function (body) {
      if (!body || body.ok !== true) throw new Error('解析播放地址失败');
      return body.data;
    });
  }

  // 轮询本机下载进度，直到这一集完整落盘。
  function waitEpisode(jobId, onProgress) {
    var started = Date.now();
    return new Promise(function (resolve, reject) {
      function tick() {
        fetch('/api/job?id=' + encodeURIComponent(jobId), { headers: authHeaders() })
          .then(function (response) {
            return response.json();
          })
          .then(function (body) {
            var data = (body && body.data) || {};
            if (data.state === 'completed') {
              resolve(data);
              return;
            }
            if (data.state === 'failed') {
              reject(new Error(data.error || '本机下载失败'));
              return;
            }
            if (Date.now() - started > 20 * 60 * 1000) {
              reject(new Error('本机下载超时'));
              return;
            }
            if (typeof onProgress === 'function') onProgress(data);
            setTimeout(tick, 1000);
          })
          .catch(function () {
            setTimeout(tick, 1500);
          });
      }
      tick();
    });
  }

  // 自动下集：看到某一集时顺手把下一集缓存到电脑（下载完成会自动预热转码）。
  var AUTONEXT_KEY = 'zgj_autonext_v1';

  function autoNextEnabled() {
    return readJSON(AUTONEXT_KEY, true) !== false;
  }

  function prefetchNextEpisode(index) {
    if (!autoNextEnabled()) return;
    var entry = state.detail;
    if (!entry || !entry.chapters || entry.chapters.length === 0) return;
    var next = index + 1;
    if (next >= entry.chapters.length) return;
    var chapter = entry.chapters[next];
    if (!chapter) return;
    fetch('/api/downloads', {
      method: 'POST',
      headers: authHeaders(),
      body: JSON.stringify({ drama: entry.drama, chapter: chapter, index: next + 1 }),
    })
      .then(function (response) {
        return response.text().then(function (text) {
          var body = null;
          try {
            body = JSON.parse(text);
          } catch (_) {}
          if (!response.ok || !body || body.ok !== true) {
            throw new Error((body && body.error) || text || '预取失败');
          }
          return body;
        });
      })
      .then(function (body) {
        var added = (body.data && body.data.added) || 0;
        if (added > 0) {
          toast('已开始缓存第 ' + (next + 1) + ' 集');
        }
      })
      .catch(function (error) {
        toast('下一集缓存失败：' + (error.message || '未知原因'));
      });
  }

  // 红果高清是 HEVC+DRM，浏览器放不了，需要电脑先转成 H.264。
  function waitTranscode(data, onProgress) {
    var started = Date.now();
    return new Promise(function (resolve, reject) {
      function tick() {
        fetch('/api/transcode?token=' + encodeURIComponent(data.token), { headers: authHeaders() })
          .then(function (response) {
            return response.json();
          })
          .then(function (body) {
            var job = (body && body.data) || {};
            if (job.state === 'done') {
              resolve(job);
              return;
            }
            if (job.state === 'failed') {
              reject(new Error(job.message || '本机转码失败'));
              return;
            }
            if (job.state === 'missing') {
              reject(new Error('转码任务已失效，请重试'));
              return;
            }
            if (Date.now() - started > 20 * 60 * 1000) {
              reject(new Error('本机转码超时'));
              return;
            }
            if (typeof onProgress === 'function') onProgress(job);
            setTimeout(tick, 1200);
          })
          .catch(function () {
            setTimeout(tick, 1500);
          });
      }
      tick();
    });
  }

  // 点播主流程：本机下载 → 本机文件播放；下载不成功才退回边下边播。
  function playMedia(index, quality, route, onProgress) {
    return requestMedia(index, quality, route, false)
      .then(function (data) {
        if (data.mode === 'transcode') {
          if (typeof onProgress === 'function') onProgress({ transcode: true, percent: data.percent });
          return waitTranscode(data, function (job) {
            if (typeof onProgress === 'function') onProgress({ transcode: true, percent: job.percent });
          }).then(function () {
            return requestMedia(index, quality, route, false);
          });
        }
        if (data.mode !== 'preparing') return data;
        if (typeof onProgress === 'function') onProgress({ state: 'queued' });
        return waitEpisode(data.jobId, onProgress).then(function () {
          return requestMedia(index, quality, route, false);
        });
      })
      .then(function (data) {
        if (data && data.mode === 'preparing') throw new Error('本机下载未完成，请重试');
        return data;
      })
      .catch(function (error) {
        return requestMedia(index, quality, route, true).catch(function () {
          throw error;
        });
      });
  }

  function renderPlayer(index) {
    var entry = state.detail;
    var drama = entry.drama;
    var reused = state.playerVideo && state.playerVideo.dataset.dramaId === drama.id
      ? state.playerVideo
      : null;
    if (reused) {
      // 先暂停再从旧位置摘下来（保持引用），稍后挂回新容器
      try {
        reused.pause();
      } catch (_) {}
      if (reused.parentNode) reused.parentNode.removeChild(reused);
    }
    view.innerHTML = '';

    var wrap = el('div', 'player');
    view.appendChild(wrap);

    var bar = el('div', 'player-bar');
    var back = el('button', 'button', '返回剧集');
    back.addEventListener('click', function () {
      location.hash = '#/detail?source=' + encodeURIComponent(drama.source || state.source) + '&id=' + encodeURIComponent(drama.id);
    });
    var prev = el('button', 'button', '上一集');
    prev.disabled = index <= 0;
    prev.addEventListener('click', function () {
      location.hash = '#/play?source=' + encodeURIComponent(drama.source || state.source) + '&id=' + encodeURIComponent(drama.id) + '&index=' + (index - 1);
    });
    var next = el('button', 'button', '下一集');
    next.disabled = index >= entry.chapters.length - 1;
    next.addEventListener('click', function () {
      location.hash = '#/play?source=' + encodeURIComponent(drama.source || state.source) + '&id=' + encodeURIComponent(drama.id) + '&index=' + (index + 1);
    });
    var routeButton = el('button', 'button', '换线路');
    var episodesButton = el('button', 'button', '选集');
    episodesButton.addEventListener('click', function () {
      openEpisodeSheet(drama, index);
    });
    var qualitySelect = document.createElement('select');
    qualitySelect.className = 'button';
    var status = el('span', 'grow', '正在解析播放地址…');
    bar.appendChild(back);
    bar.appendChild(prev);
    bar.appendChild(next);
    bar.appendChild(episodesButton);
    bar.appendChild(routeButton);
    bar.appendChild(qualitySelect);
    bar.appendChild(status);
    view.appendChild(bar);

    var title = el('div', 'meta', (drama.title || '') + ' · ' + episodeLabel(entry.chapters[index], index + 1));
    view.appendChild(title);

    var current = null;
    var lastSaved = 0;

    function recordProgress(video, force) {
      if (!video || !video.duration || !isFinite(video.duration) || video.duration <= 0) return;
      var now = Date.now();
      if (!force && now - lastSaved < 5000) return;
      lastSaved = now;
      saveProgress({
        id: drama.id,
        title: drama.title || '',
        cover: drama.cover || '',
        source: drama.source || state.source,
        index: index,
        time: Math.max(0, Math.floor(video.currentTime)),
        duration: Math.floor(video.duration),
        updated: now,
      });
    }

    function pollCache(data) {
      stopPoll();
      if (data.mode === 'localhls') {
        status.textContent = '本机已下载，直接从本机分段播放';
        return;
      }
      if (data.mode !== 'cache') {
        status.textContent = '正在播放';
        return;
      }
      if (data.local) {
        status.textContent =
          '本地已下载' + (data.quality ? ' · ' + data.quality + 'P' : '') + '，直接读取无需缓存';
        return;
      }
      var tick = function () {
        fetch(data.url + '?state=1', { headers: authHeaders() })
          .then(function (response) {
            return response.json();
          })
          .then(function (body) {
            if (!body || body.ok !== true) return;
            if (body.error) {
              status.textContent = '本机缓存失败：' + body.error;
              stopPoll();
              return;
            }
            if (body.done) {
              status.textContent = '已缓存完成，可随意拖动';
              stopPoll();
              return;
            }
            if (body.total > 0) {
              status.textContent =
                '本机缓存 ' + Math.floor((body.written / body.total) * 100) + '%（可先播放）';
            } else {
              status.textContent = '本机缓存 ' + (body.written / 1048576).toFixed(1) + ' MB';
            }
          })
          .catch(function () {});
      };
      tick();
      pollTimer = setInterval(tick, 1200);
    }

    function attach(data) {
      current = data;
      stopPoll();
      var fresh = state.playerVideo;
      var isReuse = !!(fresh && fresh.dataset.dramaId === drama.id);
      if (isReuse) {
        // 复用同一个 video：换源而不是换元素，国产内核就不会把画面接走
        if (hls) {
          try {
            hls.destroy();
          } catch (_) {}
          hls = null;
        }
        try {
          fresh.pause();
          fresh.removeAttribute('src');
          fresh.load();
        } catch (_) {}
      } else {
        destroyPlayer();
        fresh = document.createElement('video');
        fresh.id = 'video';
        fresh.controls = true;
        fresh.playsInline = true;
        fresh.autoplay = true;
        fresh.dataset.dramaId = drama.id;
        fresh.setAttribute('webkit-playsinline', 'true');
        fresh.setAttribute('x5-playsinline', 'true');
        fresh.setAttribute('x5-video-player-type', 'h5-page');
        fresh.setAttribute('x5-video-player-fullscreen', 'false');
        try {
          fresh.disablePictureInPicture = true;
        } catch (_) {}
      }
      state.playerVideo = fresh;
      if (fresh.parentNode !== wrap) wrap.appendChild(fresh);
      if (data.mode === 'live' || data.mode === 'localhls') {
        var target = data.mode === 'live' ? streamURL(data.url) : data.url;
        status.textContent = data.mode === 'localhls' ? '正在读取本机已下载剧集…' : '正在缓冲…';
        if (window.Hls && window.Hls.isSupported()) {
          hls = new window.Hls({ enableWorker: true, lowLatencyMode: false });
          hls.on(window.Hls.Events.ERROR, function (_event, info) {
            if (info && info.fatal) {
              status.textContent = '播放出错，可尝试换线路或切换画质';
            }
          });
          hls.loadSource(target);
          hls.attachMedia(fresh);
        } else {
          fresh.src = target;
        }
      } else {
        fresh.src = data.url;
        status.textContent = data.local ? '正在读取本地文件…' : '本机正在缓存…';
      }
      var playPromise = fresh.play();
      if (playPromise && playPromise.catch) {
        playPromise.catch(function () {
          // 浏览器拦了自动播放：给个明确的继续按钮，避免看起来像卡死
          if (document.getElementById('resumeTip')) return;
          var tip = el('button', 'button primary resume-tip', '点击继续播放');
          tip.id = 'resumeTip';
          tip.addEventListener('click', function () {
            tip.parentNode && tip.parentNode.removeChild(tip);
            fresh.play().catch(function () {});
          });
          view.appendChild(tip);
        });
      }
      // 续播：同一集有记录且时长吻合时，直接跳到上次位置。
      var resume = progressOf(drama.id);
      var canResume = resume && resume.index === index && resume.time > 15;
      fresh.onloadedmetadata = function () {
        if (!canResume) return;
        if (resume.duration > 0 && Math.abs(fresh.duration - resume.duration) > 30) return;
        fresh.currentTime = Math.min(resume.time, Math.max(0, fresh.duration - 5));
        status.textContent = '已续播到 ' + formatDuration(fresh.currentTime);
        canResume = false;
      };
      fresh.ontimeupdate = function () {
        recordProgress(fresh, false);
      };
      fresh.onpause = function () {
        recordProgress(fresh, true);
      };
      fresh.onerror = function () {
        status.textContent = '播放出错，可点「换线路」或返回重进';
      };
      var advanced = false;
      var goNext = function () {
        if (advanced) return;
        advanced = true;
        var nextIndex = index + 1;
        if (nextIndex >= entry.chapters.length) {
          status.textContent = '已经是最后一集了';
          var tail = progressOf(drama.id);
          if (tail) {
            tail.time = 0;
            tail.finished = true;
            tail.updated = Date.now();
            saveProgress(tail);
          }
          return;
        }
        // 直接把进度记到下一集开头，否则下次续播又会跳回结尾形成连环跳过
        saveProgress({
          id: drama.id,
          title: drama.title || '',
          cover: drama.cover || '',
          source: drama.source || state.source,
          index: nextIndex,
          time: 0,
          duration: 0,
          updated: Date.now(),
        });
        status.textContent = '本集已播完，正在准备第 ' + (nextIndex + 1) + ' 集…';
        next.click();
      };
      fresh.onended = goNext;
      var beforeUpdate = fresh.ontimeupdate;
      fresh.ontimeupdate = function () {
        if (beforeUpdate) beforeUpdate();
        // 有些流（MSE/HLS）结束时不派发 ended，用 timeupdate 兜底
        if (advanced || !fresh.duration || !isFinite(fresh.duration)) return;
        if (fresh.duration > 30 && fresh.duration - fresh.currentTime < 0.8) goNext();
      };
      pollCache(data);
      // 延迟几秒再预取，避免和起播时的缓冲抢带宽
      setTimeout(function () {
        prefetchNextEpisode(index);
      }, 3000);
    }

    function fillQualities(data) {
      qualitySelect.innerHTML = '';
      var list = (data && data.qualities) || [];
      if (list.length === 0) {
        qualitySelect.hidden = true;
        return;
      }
      qualitySelect.hidden = false;
      list.forEach(function (value) {
        var option = document.createElement('option');
        option.value = String(value);
        option.textContent = value + 'P';
        if (data.quality === value) option.selected = true;
        qualitySelect.appendChild(option);
      });
    }

    function progressText(job) {
      if (!job) return '本机正在准备下载…';
      if (job.transcode) {
        return job.percent > 0 ? '本机转码高清 ' + job.percent + '%' : '本机正在转码高清…';
      }
      if (job.total > 0 && job.progress > 0) {
        return '本机下载中 ' + Math.floor(job.progress * 100) + '%';
      }
      if (job.bytes > 0) return '本机下载中 ' + (job.bytes / 1048576).toFixed(1) + ' MB';
      return '本机正在下载这一集…';
    }

    function start(quality, route) {
      status.textContent = '正在解析播放地址…';
      playMedia(index, quality, route, function (job) {
        status.textContent =
          progressText(job) + (job.transcode ? '，完成后自动播放' : '，下载完成后自动播放');
      })
        .then(function (data) {
          fillQualities(data);
          attach(data);
        })
        .catch(function (error) {
          status.textContent = error.message || '播放失败';
        });
    }

    qualitySelect.addEventListener('change', function () {
      var value = parseInt(qualitySelect.value, 10) || 0;
      status.textContent = '正在切换画质…';
      start(value, 0);
    });

    routeButton.addEventListener('click', function () {
      var nextRoute = (current && current.route ? current.route : 0) + 1;
      if (current && nextRoute >= current.routes) {
        status.textContent = '没有更多线路了';
        return;
      }
      status.textContent = '正在切换线路…';
      start((current && current.quality) || 0, nextRoute);
    });

    start(0, 0);
    renderReadyStrip(drama);
  }

  // 移动端「已加载剧集」：本机已经下载完成的集，点一下直接播，不用等下载。
  function renderReadyStrip(drama) {
    var strip = el('div', 'ready-strip');
    view.appendChild(strip);
    fetch('/api/ready?drama=' + encodeURIComponent(drama.id), { headers: authHeaders() })
      .then(function (response) {
        return response.json();
      })
      .then(function (body) {
        var items = (body && body.data && body.data.items) || [];
        if (items.length === 0) return;
        strip.appendChild(el('span', 'ready-label', '本机已加载 ' + items.length + ' 集'));
        items.slice(0, 60).forEach(function (item) {
          var chip = el('button', 'ready-chip', '第' + item.index + '集');
          chip.title = item.transcode
            ? (item.quality ? item.quality + 'P' : '高清') + ' · 播放时自动转码'
            : (item.quality ? item.quality + 'P' : '') + ' · 直接读取本机文件';
          if (item.transcode) chip.classList.add('hd');
          chip.addEventListener('click', function () {
            location.hash =
              '#/play?source=' +
              encodeURIComponent(drama.source || state.source) +
              '&id=' +
              encodeURIComponent(drama.id) +
              '&index=' +
              (item.index - 1);
          });
          strip.appendChild(chip);
        });
      })
      .catch(function () {});
  }

  function route() {
    var hash = location.hash.replace(/^#/, '');
    var parts = hash.split('?');
    var path = parts[0] || '/';
    var params = new URLSearchParams(parts[1] || '');
    // 同一部剧内切集时保留 video 元素：一旦被移出 DOM，
    // 夸克/UC/QQ 这类国产内核会把播放中的视频接管成悬浮小窗，页面就乱了。
    var keepPlayer =
      path === '/play' &&
      state.playerVideo &&
      state.detail &&
      state.detail.drama.id === (params.get('id') || '');
    if (!keepPlayer) {
      destroyPlayer();
    }
    stopPoll();
    stopDownloadPoll();
    if (path === '/library') {
      markTab('library');
      renderLibrary();
      return;
    }
    if (path === '/rank') {
      markTab('rank');
      renderRanking(params.get('board') || '', params.get('page') || '1');
      return;
    }
    if (path === '/history') {
      markTab('history');
      renderHistory();
      return;
    }
    markTab('home');
    if (path === '/detail') {
      openDetail(params.get('source') || state.source, params.get('id') || '');
      return;
    }
    if (path === '/play') {
      var id = params.get('id') || '';
      var index = parseInt(params.get('index') || '0', 10);
      if (!isFinite(index) || index < 0) index = 0;
      if (state.detail && state.detail.drama.id === id) {
        renderPlayer(Math.min(index, state.detail.chapters.length - 1));
        return;
      }
      openDetail(params.get('source') || state.source, id).then(function () {
        if (state.detail) {
          renderPlayer(Math.min(index, state.detail.chapters.length - 1));
        }
      });
      return;
    }
    renderList();
  }

  // ---------- 选集抽屉 ----------
  function openEpisodeSheet(drama, currentIndex) {
    var entry = state.detail;
    if (!entry) return;
    var sheet = document.getElementById('episodeSheet');
    var grid = document.getElementById('sheetGrid');
    document.getElementById('sheetTitle').textContent =
      (drama.title || '选集') + ' · 共 ' + entry.chapters.length + ' 集';
    grid.innerHTML = '';
    entry.chapters.forEach(function (chapter, index) {
      var button = el(
        'button',
        'sheet-episode' + (index === currentIndex ? ' active' : ''),
        episodeLabel(chapter, index + 1)
      );
      button.addEventListener('click', function () {
        closeEpisodeSheet();
        location.hash =
          '#/play?source=' +
          encodeURIComponent(drama.source || state.source) +
          '&id=' +
          encodeURIComponent(drama.id) +
          '&index=' +
          index;
      });
      grid.appendChild(button);
    });
    sheet.hidden = false;
    var active = grid.querySelector('.active');
    if (active && active.scrollIntoView) {
      try {
        active.scrollIntoView({ block: 'center' });
      } catch (_) {}
    }
    fetch('/api/ready?drama=' + encodeURIComponent(drama.id), { headers: authHeaders() })
      .then(function (response) {
        return response.json();
      })
      .then(function (body) {
        var items = (body && body.data && body.data.items) || [];
        var loaded = {};
        items.forEach(function (item) {
          loaded[item.index] = true;
        });
        Array.prototype.forEach.call(grid.children, function (node, position) {
          if (loaded[position + 1]) node.classList.add('ready');
        });
      })
      .catch(function () {});
  }

  function closeEpisodeSheet() {
    var sheet = document.getElementById('episodeSheet');
    if (sheet) sheet.hidden = true;
  }

  // 首页「榜单直达」：把各站热榜做成一行快捷入口，比翻分类更快。
  function renderQuickBoards(box) {
    loadRankingBoards()
      .then(function (boards) {
        if (!box || !box.parentNode || boards.length === 0) return;
        box.innerHTML = '';
        var row = el('div', 'chips-row');
        row.appendChild(el('span', 'chips-label', '热门'));
        boards.slice(0, 8).forEach(function (board) {
          var chip = el('button', 'chip rank-chip', board.name);
          chip.addEventListener('click', function () {
            location.hash = '#/rank?board=' + encodeURIComponent(board.id);
          });
          row.appendChild(chip);
        });
        box.appendChild(row);
      })
      .catch(function () {});
  }

  // ---------- 榜单 ----------
  var rankingState = { boards: [], board: '', items: [], page: 1, hasMore: false, loading: false };

  function renderRanking(boardId, page) {
    stopDownloadPoll();
    var wantPage = parseInt(page, 10) || 1;
    var first = rankingState.boards.length === 0;
    if (first) {
      view.innerHTML = '';
      view.appendChild(el('div', 'center', '正在读取榜单…'));
    }
    loadRankingBoards()
      .then(function (boards) {
        if (boards.length === 0) {
          view.innerHTML = '';
          view.appendChild(el('div', 'empty-icon', '🏆'));
          view.appendChild(el('div', 'center', '当前源没有可用榜单'));
          return;
        }
        var active = boardId && boards.some(function (item) { return item.id === boardId; })
          ? boardId
          : rankingState.board && boards.some(function (item) { return item.id === boardId || item.id === rankingState.board; })
            ? rankingState.board
            : boards[0].id;
        var sameBoard = active === rankingState.board && !first;
        rankingState.board = active;
        if (!sameBoard || wantPage === 1) {
          rankingState.items = [];
          rankingState.page = 1;
        }
        renderRankingShell(boards);
        loadRankingItems(wantPage);
      })
      .catch(function (error) {
        view.innerHTML = '';
        view.appendChild(el('div', 'center', error.message || '榜单读取失败'));
      });
  }

  function loadRankingBoards() {
    if (rankingState.boards.length > 0) return Promise.resolve(rankingState.boards);
    return api({ action: 'rankingBoards' }).then(function (data) {
      rankingState.boards = ((data && data.items) || []).map(function (item) {
        return { id: item.id, name: item.name, source: item.source, description: item.description };
      });
      return rankingState.boards;
    });
  }

  function renderRankingShell(boards) {
    view.innerHTML = '';
    var row = el('div', 'chips-row');
    boards.forEach(function (item) {
      var chip = el('button', 'chip' + (item.id === rankingState.board ? ' active' : ''), item.name);
      chip.addEventListener('click', function () {
        if (item.id === rankingState.board) return;
        rankingState.board = item.id;
        rankingState.items = [];
        rankingState.page = 1;
        renderRankingShell(boards);
        loadRankingItems(1);
      });
      row.appendChild(chip);
    });
    view.appendChild(row);
    var current = boards.filter(function (item) { return item.id === rankingState.board; })[0];
    if (current && current.description) view.appendChild(el('div', 'meta rank-desc', current.description));
    rankingState.listBox = el('div', 'rank-list');
    view.appendChild(rankingState.listBox);
  }

  function loadRankingItems(page) {
    var box = rankingState.listBox;
    if (!box || rankingState.loading) return;
    rankingState.loading = true;
    var board = rankingState.board;
    api({ action: 'rankings', board: board, page: page, force: false })
      .then(function (data) {
        if (board !== rankingState.board) return;
        var items = (data && data.items) || [];
        rankingState.items = page === 1 ? items : rankingState.items.concat(items);
        rankingState.page = page;
        rankingState.hasMore = !!(data && data.hasMore) || items.length >= 20;
        renderRankingItems();
      })
      .catch(function (error) {
        if (box) {
          box.innerHTML = '';
          box.appendChild(el('div', 'center', error.message || '榜单读取失败'));
        }
      })
      .then(function () {
        rankingState.loading = false;
      });
  }

  function renderRankingItems() {
    var box = rankingState.listBox;
    if (!box) return;
    box.innerHTML = '';
    if (rankingState.items.length === 0) {
      box.appendChild(el('div', 'center', '这个榜单暂时没有内容'));
      return;
    }
    rankingState.items.forEach(function (row) {
      var drama = row.drama || {};
      var item = el('div', 'rank-item');
      var rank = row.rank || 0;
      item.appendChild(el('div', 'rank-no' + (rank <= 3 ? ' top' : ''), String(rank)));
      var img = document.createElement('img');
      img.loading = 'lazy';
      img.alt = drama.title || '';
      img.src = coverURL(drama);
      item.appendChild(img);
      var info = el('div', 'rank-info');
      info.appendChild(el('div', 'rank-title', drama.title || '未命名'));
      var bits = [];
      if (drama.episodes) bits.push('共 ' + drama.episodes + ' 集');
      if (row.metric) bits.push(row.metric);
      if (drama.category) bits.push(drama.category);
      info.appendChild(el('div', 'meta', bits.join(' · ')));
      item.appendChild(info);
      item.addEventListener('click', function () {
        location.hash =
          '#/detail?source=' +
          encodeURIComponent(drama.source || state.source) +
          '&id=' +
          encodeURIComponent(drama.id);
      });
      box.appendChild(item);
    });
    var more = el('div', 'center');
    if (rankingState.hasMore) {
      var button = el('button', 'button', '加载更多');
      button.addEventListener('click', function () {
        loadRankingItems(rankingState.page + 1);
      });
      more.appendChild(button);
    } else {
      more.appendChild(el('span', 'meta', '已经到底了'));
    }
    box.appendChild(more);
  }

  // ---------- 最近观看 ----------
  function renderHistory() {
    stopDownloadPoll();
    var list = progressList();
    view.innerHTML = '';
    if (list.length === 0) {
      view.appendChild(el('div', 'empty-icon', '🕘'));
      view.appendChild(el('div', 'center', '还没有观看记录'));
      view.appendChild(el('div', 'meta center', '点开任意一集，这里会自动记住进度'));
      return;
    }
    var head = el('div', 'section-head');
    head.appendChild(el('strong', '', '最近观看 ' + list.length + ' 部'));
    var clear = el('button', 'link', '清空');
    clear.addEventListener('click', function () {
      writeJSON(PROGRESS_KEY, {});
      renderHistory();
      toast('已清空观看记录');
    });
    head.appendChild(clear);
    view.appendChild(head);

    var box = el('div', 'history-list');
    list.forEach(function (item) {
      var row = el('div', 'history-item');
      var img = document.createElement('img');
      img.loading = 'lazy';
      img.alt = item.title || '';
      img.src = coverURL({
        id: item.id,
        source: item.source,
        cover: item.cover,
        title: item.title,
      });
      row.appendChild(img);
      var info = el('div', 'history-info');
      info.appendChild(el('div', 'history-title', item.title || '未命名'));
      info.appendChild(
        el(
          'div',
          'meta',
          '第 ' + (item.index + 1) + ' 集 · 看到 ' + formatDuration(item.time) +
            (item.duration ? ' / ' + formatDuration(item.duration) : '')
        )
      );
      var bar = el('div', 'continue-bar');
      var fill = el('span', 'continue-fill');
      var ratio = item.duration > 0 ? Math.min(1, item.time / item.duration) : 0;
      fill.style.width = Math.round(ratio * 100) + '%';
      bar.appendChild(fill);
      info.appendChild(bar);
      row.appendChild(info);

      var actions = el('div', 'history-actions');
      var play = el('button', 'button primary small', '继续');
      play.addEventListener('click', function () {
        location.hash =
          '#/play?source=' +
          encodeURIComponent(item.source || state.source) +
          '&id=' +
          encodeURIComponent(item.id) +
          '&index=' +
          item.index;
      });
      actions.appendChild(play);
      var remove = el('button', 'button small', '删除');
      remove.addEventListener('click', function () {
        var all = readJSON(PROGRESS_KEY, {});
        delete all[item.id];
        writeJSON(PROGRESS_KEY, all);
        renderHistory();
      });
      actions.appendChild(remove);
      row.appendChild(actions);
      box.appendChild(row);
    });
    view.appendChild(box);
  }

  // ---------- 本机：下载任务 + 已就绪剧集 ----------
  var downloadTimer = null;

  function stopDownloadPoll() {
    if (downloadTimer) {
      clearInterval(downloadTimer);
      downloadTimer = null;
    }
  }

  function downloadStateText(job) {
    if (job.state === 'completed') return '已就绪';
    if (job.state === 'failed') return job.error || '下载失败';
    if (job.state === 'paused') return '已暂停';
    if (job.state === 'queued') return '排队中';
    if (job.total > 0) return '下载中 ' + Math.floor((job.progress || 0) * 100) + '%';
    if (job.bytes > 0) return '下载中 ' + formatSize(job.bytes);
    return '正在准备…';
  }

  function cancelDownload(payload, onDone) {
    fetch('/api/download/cancel', {
      method: 'POST',
      headers: authHeaders(),
      body: JSON.stringify(payload || {}),
    })
      .then(function (response) {
        return response.text().then(function (text) {
          var body = null;
          try {
            body = JSON.parse(text);
          } catch (_) {}
          if (!response.ok || !body || body.ok !== true) {
            throw new Error((body && body.error) || text || '取消失败');
          }
          return body;
        });
      })
      .then(function (body) {
        var count = (body.data && body.data.count) || 0;
        toast(count > 1 ? '已取消 ' + count + ' 个任务' : '已取消');
        if (onDone) onDone();
      })
      .catch(function (error) {
        toast(error.message || '取消失败');
        if (onDone) onDone();
      });
  }

  function renderDownloads(box) {
    fetch('/api/downloads', { headers: authHeaders() })
      .then(function (response) {
        return response.json();
      })
      .then(function (body) {
        var items = (body && body.data && body.data.items) || [];
        box.innerHTML = '';
        var active = items.filter(function (item) {
          return item.state !== 'completed' && item.state !== 'paused';
        });
        var done = items.filter(function (item) {
          return item.state === 'completed';
        });
        var failedCount = items.filter(function (item) {
          return item.state === 'failed';
        }).length;
        var head = el('div', 'section-head');
        head.appendChild(el('strong', '', '下载任务'));
        var headActions = el('div', 'head-actions');
        var autoLabel = el('label', 'switch');
        var autoBox = document.createElement('input');
        autoBox.type = 'checkbox';
        autoBox.checked = autoNextEnabled();
        autoBox.addEventListener('change', function () {
          writeJSON(AUTONEXT_KEY, autoBox.checked);
          toast(autoBox.checked ? '已开启：看一集自动缓存下一集' : '已关闭自动下集');
        });
        autoLabel.appendChild(autoBox);
        autoLabel.appendChild(el('span', '', '自动下集'));
        headActions.appendChild(autoLabel);
        headActions.appendChild(
          el('span', 'meta', active.length + ' 进行中 · ' + done.length + ' 已完成')
        );
        if (active.length > 0) {
          var stopAll = el('button', 'link', '全部取消');
          stopAll.addEventListener('click', function () {
            if (!window.confirm('取消当前所有进行中的下载？')) return;
            cancelDownload({ all: true, action: 'remove' }, function () {
              renderDownloads(box);
            });
          });
          headActions.appendChild(stopAll);
        }
        if (failedCount > 0) {
          var clearFailed = el('button', 'link', '清除失败');
          clearFailed.addEventListener('click', function () {
            cancelDownload({ all: true, failedOnly: true, action: 'remove' }, function () {
              renderDownloads(box);
            });
          });
          headActions.appendChild(clearFailed);
        }
        head.appendChild(headActions);
        box.appendChild(head);
        if (items.length === 0) {
          box.appendChild(
            el('div', 'meta', '还没有下载任务。播放任意一集会先把这一集缓存到电脑。')
          );
          return;
        }
        var list = el('div', 'download-list');
        items.slice(0, 40).forEach(function (job) {
          var row = el('div', 'download-item');
          var main = el('div', 'download-main');
          main.appendChild(el('div', 'download-title', job.title || '未命名'));
          main.appendChild(
            el('div', 'meta', '第 ' + job.index + ' 集 · ' + downloadStateText(job))
          );
          var bar = el('div', 'continue-bar');
          var fill = el('span', 'continue-fill');
          var percent =
            job.total > 0 ? Math.min(100, Math.round((job.progress || 0) * 100)) : 0;
          fill.style.width = percent + '%';
          if (job.state === 'failed') fill.classList.add('failed');
          bar.appendChild(fill);
          main.appendChild(bar);
          row.appendChild(main);
          if (job.state !== 'completed') {
            var actions = el('div', 'download-actions');
            if (job.state === 'paused') {
              var resume = el('button', 'button small', '继续');
              resume.addEventListener('click', function () {
                cancelDownload({ id: job.id, action: 'resume' }, function () {
                  renderDownloads(box);
                });
              });
              actions.appendChild(resume);
            }
            var cancel = el('button', 'button small', '取消');
            cancel.addEventListener('click', function () {
              cancelDownload({ id: job.id, action: 'remove' }, function () {
                renderDownloads(box);
              });
            });
            actions.appendChild(cancel);
            row.appendChild(actions);
          } else {
            var play = el('button', 'button small primary', '播放');
            play.addEventListener('click', function () {
              location.hash =
                '#/play?source=' +
                encodeURIComponent(job.source) +
                '&id=' +
                encodeURIComponent(job.dramaId) +
                '&index=' +
                (job.index - 1);
            });
            row.appendChild(play);
          }
          list.appendChild(row);
        });
        box.appendChild(list);
      })
      .catch(function () {});
  }

  function renderLibrary() {
    view.innerHTML = '';
    var downloads = el('div', 'downloads');
    var library = el('div', 'library');
    view.appendChild(downloads);
    view.appendChild(library);
    renderDownloads(downloads);
    renderReadyLibrary(library);
    stopDownloadPoll();
    downloadTimer = setInterval(function () {
      if (location.hash.indexOf('/library') < 0) {
        stopDownloadPoll();
        return;
      }
      renderDownloads(downloads);
    }, 2500);
  }

  function renderReadyLibrary(box) {
    box.innerHTML = '';
    box.appendChild(el('div', 'center', '正在读取本机剧库…'));
    fetch('/api/library', { headers: authHeaders() })
      .then(function (response) {
        return response.json();
      })
      .then(function (body) {
        var items = (body && body.data && body.data.items) || [];
        box.innerHTML = '';
        if (items.length === 0) {
          box.appendChild(el('div', 'empty-icon', '📼'));
          box.appendChild(el('div', 'center', '本机还没有可直接播放的剧集'));
          box.appendChild(
            el('div', 'meta center', '播放时会自动把这一集下载到电脑，下次打开就能秒开')
          );
          return;
        }
        var total = 0;
        items.forEach(function (item) {
          total += item.bytes || 0;
        });
        var head = el('div', 'section-head');
        head.appendChild(el('strong', '', '本机已就绪 ' + items.length + ' 部'));
        head.appendChild(el('span', 'meta', formatSize(total)));
        box.appendChild(head);
        var grid = el('div', 'grid');
        items.forEach(function (item) {
          var card = el('div', 'card');
          card.appendChild(
            poster(
              {
                id: item.id,
                source: item.source,
                cover: item.cover,
                title: item.title,
                episodes: item.episodes,
              },
              function () {
                location.hash =
                  '#/detail?source=' +
                  encodeURIComponent(item.source) +
                  '&id=' +
                  encodeURIComponent(item.id);
              }
            )
          );
          card.appendChild(el('div', 'title', item.title || '未命名'));
          card.appendChild(el('div', 'meta', item.count + ' 集 · ' + formatSize(item.bytes)));
          grid.appendChild(card);
        });
        box.appendChild(grid);
      })
      .catch(function (error) {
        box.innerHTML = '';
        box.appendChild(el('div', 'center', error.message || '读取本机剧库失败'));
      });
  }

  // ---------- 底部导航 ----------
  function markTab(name) {
    var tabs = document.getElementById('tabbar');
    if (!tabs) return;
    Array.prototype.forEach.call(tabs.children, function (node) {
      node.classList.toggle('active', node.getAttribute('data-tab') === name);
    });
  }

  function bindTabs() {
    var tabs = document.getElementById('tabbar');
    if (!tabs) return;
    tabs.addEventListener('click', function (event) {
      var node = event.target;
      while (node && node !== tabs && !node.getAttribute('data-tab')) node = node.parentNode;
      if (!node || node === tabs) return;
      var tab = node.getAttribute('data-tab');
      if (tab === 'library') {
        location.hash = '#/library';
        return;
      }
      if (tab === 'rank') {
        location.hash = '#/rank';
        return;
      }
      if (tab === 'history') {
        location.hash = '#/history';
        return;
      }
      state.query = '';
      if (location.hash === '#/' || location.hash === '') {
        loadCatalog(true);
        return;
      }
      location.hash = '#/';
    });
  }

  // ---------- 搜索历史提示 ----------
  function renderSuggest() {
    var box = document.getElementById('suggest');
    if (!box) return;
    var list = searchHistory();
    box.innerHTML = '';
    if (list.length === 0) {
      box.hidden = true;
      return;
    }
    var head = el('div', 'suggest-head');
    head.appendChild(el('span', '', '最近搜索'));
    var clear = el('button', 'link', '清除');
    clear.addEventListener('click', function () {
      writeJSON(SEARCH_KEY, []);
      box.hidden = true;
    });
    head.appendChild(clear);
    box.appendChild(head);
    var row = el('div', 'suggest-row');
    list.forEach(function (text) {
      var chip = el('button', 'chip', text);
      chip.addEventListener('mousedown', function (event) {
        event.preventDefault();
        var input = document.getElementById('searchInput');
        input.value = text;
        box.hidden = true;
        document.getElementById('searchForm').dispatchEvent(new Event('submit'));
      });
      row.appendChild(chip);
    });
    box.appendChild(row);
    box.hidden = false;
  }

  // ---------- 键盘 / 遥控器快捷键 ----------
  document.addEventListener('keydown', function (event) {
    var tag = (event.target && event.target.tagName) || '';
    if (/input|textarea|select/i.test(tag)) return;
    var video = document.getElementById('video');
    if (!video) return;
    if (event.key === ' ' || event.key === 'k' || event.key === 'K') {
      event.preventDefault();
      if (video.paused) video.play().catch(function () {});
      else video.pause();
      return;
    }
    if (event.key === 'ArrowLeft') {
      video.currentTime = Math.max(0, video.currentTime - 10);
      return;
    }
    if (event.key === 'ArrowRight') {
      video.currentTime = Math.min(video.duration || video.currentTime + 10, video.currentTime + 10);
      return;
    }
    if (event.key === 'f' || event.key === 'F') {
      if (document.fullscreenElement) document.exitFullscreen();
      else if (document.documentElement.requestFullscreen) document.documentElement.requestFullscreen();
    }
  });

  document.addEventListener('click', function (event) {
    var target = event.target;
    if (target && target.getAttribute && target.getAttribute('data-close')) closeEpisodeSheet();
  });

  document.getElementById('searchInput').addEventListener('focus', renderSuggest);
  document.getElementById('searchInput').addEventListener('blur', function () {
    setTimeout(function () {
      var box = document.getElementById('suggest');
      if (box) box.hidden = true;
    }, 160);
  });

  document.getElementById('searchForm').addEventListener('submit', function (event) {
    event.preventDefault();
    var value = document.getElementById('searchInput').value.trim();
    var suggest = document.getElementById('suggest');
    if (suggest) suggest.hidden = true;
    if (value) rememberSearch(value);
    state.query = value;
    state.page = 1;
    state.items = [];
    location.hash = '#/';
    if (!value) {
      loadCategories().then(function () {
        loadCatalog(true);
      });
      return;
    }
    loadCatalog(true);
  });


  window.addEventListener('hashchange', route);

  function boot() {
    bindTabs();
    var saved = '';
    try {
      saved = localStorage.getItem('zgj_web_token') || '';
    } catch (_) {}
    state.token = saved;
    var headers = {};
    if (saved) headers['X-Web-Token'] = saved;
    fetch('/api/hello', { headers: headers })
      .then(function (response) {
        if (response.status === 401) {
          askToken();
          throw new Error('需要访问口令');
        }
        return response.json();
      })
      .then(function (body) {
        if (!body || body.ok !== true) throw new Error('网页服务未就绪');
        state.sources = body.sources || [];
        if (state.sources.length === 0) {
          view.innerHTML = '';
          view.appendChild(el('div', 'center', '当前版本没有可访问的站源'));
          return;
        }
        state.source = state.sources[0].id;
        renderSources();
        document.getElementById('hint').textContent =
          '局域网网页版 · 播放数据由电脑本机转发，请不要关闭电脑上的应用';
        loadCategories().then(function () {
          loadCatalog(true);
        });
        // 本机还在探测各源连通性，稍后再刷新一次，把连不上的源隐藏掉。
        setTimeout(refreshSources, 5200);
        setTimeout(refreshSources, 12000);
        setTimeout(refreshSources, 30000);
      })
      .catch(function (error) {
        view.innerHTML = '';
        view.appendChild(el('div', 'center', error.message || '无法连接到本机服务'));
      });
  }

  // 源列表刷新：连不上的源由本机探测后过滤掉，避免移动端点进去一直转圈。
  function refreshSources() {
    fetch('/api/hello', { headers: authHeaders() })
      .then(function (response) {
        return response.json();
      })
      .then(function (body) {
        var items = (body && body.sources) || [];
        if (items.length === 0) return;
        var ids = items.map(function (item) {
          return item.id;
        });
        var current = state.sources.map(function (item) {
          return item.id;
        });
        if (ids.join(',') === current.join(',')) return;
        state.sources = items;
        if (ids.indexOf(state.source) < 0) {
          state.source = ids[0];
          renderSources();
          loadCategories().then(function () {
            loadCatalog(true);
          });
          return;
        }
        renderSources();
      })
      .catch(function () {});
  }

  boot();
})();
