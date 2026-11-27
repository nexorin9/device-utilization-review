/* 医学装备科设备使用强度判定系统 · 设备目录视图
 *
 * 这一版脚本接上了真数据：左侧三级浏览树（科室 → 类别 → 设备）取自
 * /api/v1/catalog/tree，右��设备表取自 /api/v1/devices。两者是同一期的
 * 同一份数据，只是组织方式不同。
 *
 * 四条纪律：
 *
 *  1. **筛选与排序落在 URL 上**：刷新页面、把这页链接发给同事，看到的
 *     是同一屏。URL 是唯一的状态载体，不另开一块「界面状态」。
 *  2. **口径不重算**：结论、基线、阈值、采集状态全部来自服务端算好的
 *     结果，界面只负责显示。界面自己再算一遍，两边迟早对不上。
 *  3. **失败不装成空**：取数失败显示错误码与重试入口；只有真的没有数据
 *     才显示空态。把失败画成「这一期没有设备」，设备科会以为设备都停了。
 *  4. **数据到达即刷新**：订阅服务端推流，事实到达或命中产生时自动重取，
 *     常驻服务才算数。
 */
(function () {
  "use strict";

  var app = document.getElementById("app");
  var treeBody = document.getElementById("tree-body");
  var rowsBody = document.getElementById("device-rows");
  var filterCount = document.getElementById("filter-count");
  var footCount = document.getElementById("device-foot-count");
  var pageIndicator = document.getElementById("page-indicator");
  var pagePrev = document.getElementById("page-prev");
  var pageNext = document.getElementById("page-next");
  var searchInput = document.getElementById("device-search");
  var errorDesc = document.getElementById("device-error-desc");
  var cardinalityRows = document.getElementById("cardinality-rows");
  var cardinalityCards = document.getElementById("cardinality-cards");
  var cardinalityErrorDesc = document.getElementById("cardinality-error-desc");
  var interruptionRows = document.getElementById("interruption-rows");
  var interruptionSummary = document.getElementById("interruption-summary");
  var interruptionErrorDesc = document.getElementById("interruption-error-desc");

  var DEFAULT_PAGE_SIZE = 50;
  var SORTABLE = {
    name: "设备",
    dept_code: "科室",
    category: "类别",
    recent_avg: "近期日均",
    baseline_value: "同期基线",
    last_used_at: "最近使用",
    bound_rows: "流水行"
  };

  /* --- 状态：从 URL 读，写回 URL ---------------------------------------- */
  var state = {
    dept: "",
    category: "",
    status: "",
    verdict: "",
    ingest: "",
    sort: "asset_no",
    order: "asc",
    page: 1,
    page_size: DEFAULT_PAGE_SIZE,
    q: ""
  };

  function readState() {
    var raw = new URLSearchParams(window.location.search);
    // 设备目录的筛选只在设备目录这一屏的路径上读：/hits?verdict=idle 是
    // 命中项的筛选，混进设备目录会让两屏互相串味。
    if (window.location.pathname === "/") {
      ["dept", "category", "status", "verdict", "ingest", "sort", "order", "q"].forEach(function (key) {
        var v = raw.get(key);
        if (v !== null) {
          state[key] = v;
        }
      });
      var page = parseInt(raw.get("page"), 10);
      if (page > 0) {
        state.page = page;
      }
      var size = parseInt(raw.get("page_size"), 10);
      if (size > 0) {
        state.page_size = size;
      }
    }
    if (!SORTABLE[state.sort]) {
      state.sort = "asset_no";
    }
    if (state.order !== "asc" && state.order !== "desc") {
      state.order = "asc";
    }
    // 令牌从 URL 取（服务端配了令牌时用）：浏览器 EventSource 不能自定义
    // 请求头，只能走查询参数。
    state.token = raw.get("token") || "";
  }

  function writeState() {
    var params = new URLSearchParams();
    ["dept", "category", "status", "verdict", "ingest", "q"].forEach(function (key) {
      if (state[key]) {
        params.set(key, state[key]);
      }
    });
    if (state.sort !== "asset_no") {
      params.set("sort", state.sort);
    }
    if (state.order !== "asc") {
      params.set("order", state.order);
    }
    if (state.page > 1) {
      params.set("page", String(state.page));
    }
    if (state.page_size !== DEFAULT_PAGE_SIZE) {
      params.set("page_size", String(state.page_size));
    }
    if (state.token) {
      params.set("token", state.token);
    }
    var query = params.toString();
    // 设备目录的筛选只落在根路径上：另两屏（/cardinality、/interruptions）
    // 各自有自己的路径，筛选参数跟着路径走才不会串味。
    var url = "/" + (query ? "?" + query : "");
    window.history.replaceState(null, "", url);
  }

  /* --- 请求 ------------------------------------------------------------- */
  function apiUrl(path, params) {
    var query = params.toString();
    if (state.token) {
      query = query ? query + "&token=" + encodeURIComponent(state.token) : "token=" + encodeURIComponent(state.token);
    }
    return path + (query ? "?" + query : "");
  }

  function fetchJSON(path, params) {
    return window.fetch(apiUrl(path, params), { cache: "no-store" }).then(function (resp) {
      return resp.json().then(function (body) {
        if (!resp.ok) {
          var err = new Error((body && body.error && body.error.message) || "HTTP " + resp.status);
          err.code = (body && body.error && body.error.code) || "HTTP_" + resp.status;
          err.field = body && body.error && body.error.field;
          throw err;
        }
        return body;
      });
    });
  }

  /* --- 渲染：设备表 ------------------------------------------------------ */
  var VERDICT_TEXT = {
    idle: "闲置嫌疑",
    not_idle: "未闲置",
    insufficient_data: "数据不全",
    ambiguous: "绑定歧义"
  };
  var VERDICT_CLASS = {
    idle: "badge-danger",
    not_idle: "badge-success",
    insufficient_data: "badge-warning",
    ambiguous: "badge-warning"
  };
  var INGEST_TEXT = {
    reporting: "正常上报",
    interrupted: "采集中断",
    silent: "从未上报",
    excluded: "本期排除"
  };
  var INGEST_CLASS = {
    reporting: "badge-success",
    interrupted: "badge-danger",
    silent: "badge-warning",
    excluded: "badge-neutral"
  };

  function num(value) {
    if (value === null || value === undefined) {
      return "—";
    }
    return Number(value).toFixed(2);
  }

  function text(value) {
    return value === null || value === undefined || value === "" ? "—" : value;
  }

  function el(tag, className, content) {
    var node = document.createElement(tag);
    if (className) {
      node.className = className;
    }
    if (content !== undefined && content !== null) {
      node.textContent = content;
    }
    return node;
  }

  function badge(textValue, className, title) {
    var node = el("span", "badge " + className, textValue);
    if (title) {
      node.title = title;
    }
    return node;
  }

  function renderRows(items) {
    rowsBody.textContent = "";
    items.forEach(function (d) {
      var tr = document.createElement("tr");

      var tdDevice = el("td", "col-device");
      var stack = el("div", "cell-stack");
      stack.appendChild(el("span", "cell-strong", text(d.name)));
      stack.appendChild(el("span", "cell-sub", d.asset_no + (d.model ? " · " + d.model : "")));
      tdDevice.appendChild(stack);
      tr.appendChild(tdDevice);

      tr.appendChild(el("td", "col-dept", text(d.dept_name || d.dept_code)));

      tr.appendChild(el("td", "col-category", text(d.category)));

      var tdVerdict = el("td");
      if (d.verdict) {
        tdVerdict.appendChild(badge(VERDICT_TEXT[d.verdict] || d.verdict, VERDICT_CLASS[d.verdict] || "badge-neutral", d.reason || ""));
      } else {
        tdVerdict.appendChild(el("span", "cell-muted", "未参与判定"));
      }
      tr.appendChild(tdVerdict);

      // 没参与判定的设备（一条流水都没绑上 / 被排除）不显示 0.00 ——
      // 「没算过」与「算出来是 0」是两件事，混起来会让人以为设备真的一次没用。
      var judged = !!d.verdict;
      tr.appendChild(el("td", "num", judged ? num(d.recent_avg) : "—"));
      tr.appendChild(el("td", "num", judged ? num(d.baseline_value) : "—"));
      tr.appendChild(el("td", "num", judged && d.threshold ? num(d.threshold) : "—"));

      var tdIngest = el("td");
      // 徽标的悬停说明里带上绑上流水行数：这台设备这一期到底有多少行数据
      // 进来 —— 不单开一列，但随时能查。
      var ingestTitle = (d.ingest_detail || "") +
        "；这一期绑上 " + (d.bound_rows || 0) + " 行流水" +
        (d.last_data_day ? "；最近一条流水 " + d.last_data_day : "");
      tdIngest.appendChild(badge(INGEST_TEXT[d.ingest_status] || d.ingest_status || "—", INGEST_CLASS[d.ingest_status] || "badge-neutral", ingestTitle));
      tr.appendChild(tdIngest);

      var tdWhen = el("td", "col-when");
      if (d.last_used_at) {
        tdWhen.appendChild(el("span", "cell-num", d.last_used_at));
      } else {
        tdWhen.appendChild(el("span", "cell-muted", "—"));
      }
      tr.appendChild(tdWhen);

      rowsBody.appendChild(tr);
    });
  }

  /* --- 渲染：三级浏览树 -------------------------------------------------- */
  function caretIcon() {
    var svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
    svg.setAttribute("class", "icon icon-sm tree-caret");
    var use = document.createElementNS("http://www.w3.org/2000/svg", "use");
    use.setAttribute("href", "/static/icons/lucide.svg#i-chevron-right");
    svg.appendChild(use);
    return svg;
  }

  /* 展开状态：按节点键记住哪些层是展开的。默认只展开科室层，类别层与
   * 设备层收着 —— 三级浏览要能一级一级往下走，不要一屏摊到底。 */
  var expanded = {};
  var lastTree = null;

  /* 只重画树，不重新取数：展开/收起是纯界面动作，没必要再问服务端一次。 */
  function loadTree() {
    if (lastTree) {
      renderTree(lastTree);
    }
  }

  function nodeKey(deptCode, category) {
    return deptCode + "/" + (category || "");
  }

  function isExpanded(deptCode, category) {
    var key = nodeKey(deptCode, category);
    if (expanded[key] !== undefined) {
      return expanded[key];
    }
    // 默认：科室层展开，类别层收起。
    return !category;
  }

  function rowButton(opts) {
    var row = el("div", "tree-row " + opts.className);

    if (opts.caret) {
      var caret = document.createElement("button");
      caret.type = "button";
      caret.className = "tree-caret-btn";
      caret.setAttribute("aria-label", opts.caretLabel);
      caret.appendChild(caretIcon());
      caret.addEventListener("click", opts.onToggle);
      row.appendChild(caret);
    }

    var label = document.createElement("button");
    label.type = "button";
    label.className = "tree-label-btn";
    var labelText = el("span", "tree-label", opts.label);
    label.appendChild(labelText);
    if (opts.count !== undefined) {
      label.appendChild(el("span", "tree-count", opts.count));
    }
    if (opts.rate !== undefined) {
      var rate = el("span", "tree-rate", opts.rate);
      if (opts.rateLow) {
        rate.className = "tree-rate is-low";
      }
      label.appendChild(rate);
    }
    label.title = opts.title || "";
    label.addEventListener("click", opts.onClick);
    row.appendChild(label);
    return row;
  }

  function renderTree(tree) {
    treeBody.textContent = "";
    var depts = (tree && tree.depts) || [];
    if (depts.length === 0) {
      treeBody.appendChild(el("p", "tree-empty", "还没有台账数据。先确认资产台账导出是否已投递。"));
      return;
    }

    var ul = el("ul", "tree");
    depts.forEach(function (dept) {
      var deptNode = el("li", "tree-node");
      var deptActive = state.dept === dept.dept_code;
      var deptOpen = isExpanded(dept.dept_code, "");
      if (deptOpen) {
        deptNode.className = "tree-node is-open";
      }

      var deptRow = rowButton({
        className: "tree-row-dept" + (deptActive ? " is-active" : ""),
        caret: true,
        caretLabel: "展开或收起 " + (dept.dept_name || dept.dept_code),
        label: dept.dept_name || dept.dept_code,
        count: dept.devices + " 台",
        rate: "绑定 " + Math.round((dept.bind_rate || 0) * 100) + "%",
        rateLow: dept.bind_rate < 1,
        title: "在册未注销 " + dept.scoped_devices + " 台，绑上流水 " + dept.bound_devices + " 台",
        onToggle: function () {
          expanded[nodeKey(dept.dept_code, "")] = !deptOpen;
          loadTree();
        },
        onClick: function () {
          setState({ dept: deptActive ? "" : dept.dept_code, category: "", page: 1 });
        }
      });
      deptNode.appendChild(deptRow);

      var children = el("ul", "tree-children");
      (dept.categories || []).forEach(function (cat) {
        var catNode = el("li", "tree-node");
        var catActive = state.dept === dept.dept_code && state.category === cat.category;
        var catOpen = isExpanded(dept.dept_code, cat.category);
        if (catOpen) {
          catNode.className = "tree-node is-open";
        }

        var catRow = rowButton({
          className: "tree-row-cat" + (catActive ? " is-active" : ""),
          caret: true,
          caretLabel: "展开或收起 " + cat.category,
          label: cat.category,
          count: cat.devices + " 台",
          rate: "绑定 " + Math.round((cat.bind_rate || 0) * 100) + "%",
          rateLow: cat.bind_rate < 1,
          title: "在册未注销 " + cat.scoped_devices + " 台，绑上流水 " + cat.bound_devices + " 台",
          onToggle: function () {
            expanded[nodeKey(dept.dept_code, cat.category)] = !catOpen;
            loadTree();
          },
          onClick: function () {
            setState({
              dept: dept.dept_code,
              category: catActive ? "" : cat.category,
              page: 1
            });
          }
        });
        catNode.appendChild(catRow);

        var deviceList = el("ul", "tree-children");
        (cat.devices_list || []).forEach(function (dev) {
          var devNode = el("li", "tree-node");
          var devActive = state.q === dev.asset_no;
          var devRow = rowButton({
            className: "tree-row-device" + (devActive ? " is-active" : ""),
            label: dev.name || dev.asset_no,
            count: dev.asset_no,
            title: (dev.name || "") + "（" + dev.asset_no + "）",
            onClick: function () {
              setState({ dept: dept.dept_code, category: cat.category, q: dev.asset_no, page: 1 });
            }
          });
          devNode.appendChild(devRow);
          deviceList.appendChild(devNode);
        });
        catNode.appendChild(deviceList);
        children.appendChild(catNode);
      });
      deptNode.appendChild(children);
      ul.appendChild(deptNode);
    });
    treeBody.appendChild(ul);
  }

  /* --- 筛选条与排序按钮 -------------------------------------------------- */
  function syncControls() {
    document.querySelectorAll(".filter-chip[data-filter]").forEach(function (chip) {
      var key = chip.dataset.filter;
      chip.classList.toggle("is-active", state[key] === chip.dataset.value);
    });
    if (searchInput && searchInput.value !== state.q) {
      searchInput.value = state.q;
    }
    document.querySelectorAll(".th-sort[data-sort]").forEach(function (btn) {
      var key = btn.dataset.sort;
      var active = state.sort === key;
      btn.classList.toggle("is-sorted", active);
      btn.classList.toggle("is-desc", active && state.order === "desc");
      var th = btn.closest("th");
      if (th) {
        th.setAttribute("aria-sort", active ? (state.order === "asc" ? "ascending" : "descending") : "none");
      }
    });
  }

  function setState(patch) {
    Object.keys(patch).forEach(function (key) {
      state[key] = patch[key];
    });
    writeState();
    syncControls();
    load();
  }

  document.querySelectorAll(".filter-chip[data-filter]").forEach(function (chip) {
    chip.addEventListener("click", function () {
      // 筛选条与浏览树是**叠加**的：在某个科室下点「采集中断」，看的是
      // 「这个科室里采集中断的设备」，不是把科室选择冲掉。
      var patch = { page: 1 };
      patch[chip.dataset.filter] = chip.dataset.value;
      setState(patch);
    });
  });

  document.querySelectorAll(".th-sort[data-sort]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var key = btn.dataset.sort;
      if (state.sort === key) {
        setState({ order: state.order === "asc" ? "desc" : "asc", page: 1 });
      } else {
        setState({ sort: key, order: "asc", page: 1 });
      }
    });
  });

  var resetBtn = document.getElementById("tree-reset");
  if (resetBtn) {
    resetBtn.addEventListener("click", function () {
      setState({ dept: "", category: "", q: "", page: 1 });
    });
  }

  if (searchInput) {
    var timer = null;
    searchInput.addEventListener("input", function () {
      window.clearTimeout(timer);
      timer = window.setTimeout(function () {
        setState({ q: searchInput.value.trim(), page: 1 });
      }, 250);
    });
  }

  if (pagePrev) {
    pagePrev.addEventListener("click", function () {
      if (state.page > 1) {
        setState({ page: state.page - 1 });
      }
    });
  }
  if (pageNext) {
    pageNext.addEventListener("click", function () {
      setState({ page: state.page + 1 });
    });
  }

  var emptyRetry = document.getElementById("empty-retry");
  if (emptyRetry) {
    emptyRetry.addEventListener("click", function () {
      load();
    });
  }
  var errorRetry = document.getElementById("error-retry");
  if (errorRetry) {
    errorRetry.addEventListener("click", function () {
      load();
    });
  }
  document.querySelectorAll("[data-goto-view]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      showView(btn.dataset.gotoView, true);
    });
  });

  /* --- 两屏的重试入口 ---------------------------------------------------- */
  [
    ["cardinality-reload", loadCardinality],
    ["cardinality-empty-retry", loadCardinality],
    ["cardinality-error-retry", loadCardinality],
    ["interruption-reload", loadInterruptions],
    ["interruption-empty-retry", loadInterruptions],
    ["interruption-error-retry", loadInterruptions]
  ].forEach(function (pair) {
    var node = document.getElementById(pair[0]);
    if (node) {
      node.addEventListener("click", function () {
        pair[1]();
      });
    }
  });

  /* --- 顶部状态条 -------------------------------------------------------- */
  function renderStats(stats) {
    var service = document.getElementById("status-service");
    var watermark = document.getElementById("status-watermark");
    var bindrate = document.getElementById("status-bindrate");
    var evalAt = document.getElementById("status-eval");
    if (!stats) {
      return;
    }
    if (watermark) {
      watermark.textContent = stats.facts + " 行" + (stats.dirty_rows ? "（脏行 " + stats.dirty_rows + "）" : "");
      watermark.classList.remove("status-value-muted");
      watermark.title = "本期参与判定的事实行数；脏行单独计数，不静默丢弃";
    }
    if (bindrate) {
      bindrate.textContent = (stats.bind_rate * 100).toFixed(1) + "%（" + stats.bound_devices + "/" + stats.devices + " 台）";
      bindrate.classList.remove("status-value-muted");
      bindrate.title = "绑定成功率（设备口径）：绑上流水台数 ÷ 在册未注销台数";
    }
    if (evalAt) {
      var day = String(stats.eval_at || "").slice(0, 10);
      evalAt.textContent = day || "—";
      evalAt.classList.remove("status-value-muted");
    }
    if (service) {
      service.textContent = "运行中";
    }
  }

  /* --- 取数 -------------------------------------------------------------- */
  var loading = false;

  /* 每屏各有自己的状态：骨架 / 满数据 / 空 / 错。
   *
   * 状态挂在**面板**上而不是整个应用上 —— 三屏的数据成熟度不一样（设备
   * 目录取完了，维度基数还在取），共用一个状态会让先取完的那屏把还在转
   * 骨架的那屏也画成满数据。 */
  function setPanelState(view, value) {
    var panel = document.querySelector('.view-panel[data-view="' + view + '"]');
    if (panel) {
      panel.dataset.state = value;
    }
  }

  function load() {
    if (loading) {
      return;
    }
    loading = true;
    var view = app.dataset.view;
    var job = loadForView(view);
    job.then(function () {
      loading = false;
    });
  }

  /* 每屏各有自己的取数函数；顺带把侧边栏的待处理条数刷新一下
   * （命中项与两处待处理队列共用同一期快照）。 */
  function loadForView(view) {
    if (view === "cardinality") {
      return loadCardinality();
    }
    if (view === "interruptions") {
      return loadInterruptions();
    }
    if (view === "hits") {
      return loadHits();
    }
    if (view === "pending") {
      return loadPending();
    }
    if (view === "ambiguity") {
      return loadAmbiguity();
    }
    return loadDevices();
  }

  function loadDevices() {
    setPanelState("devices", "loading");

    var params = new URLSearchParams();
    params.set("page", String(state.page));
    params.set("page_size", String(state.page_size));
    params.set("sort", state.sort);
    params.set("order", state.order);
    ["dept", "category", "status", "verdict", "ingest", "q"].forEach(function (key) {
      if (state[key]) {
        params.set(key, state[key]);
      }
    });

    return fetchJSON("/api/v1/devices", params)
      .then(function (body) {
        var items = body.items || [];
        renderRows(items);
        renderStats(body.stats);
        var page = body.page || {};
        var total = page.total || 0;
        var totalPages = page.total_pages || 1;
        if (filterCount) {
          filterCount.textContent = "共 " + total + " 条";
        }
        if (footCount) {
          footCount.textContent = "共 " + total + " 条 · 每页 " + page.page_size + " 条";
        }
        if (pageIndicator) {
          pageIndicator.textContent = page.page + " / " + totalPages;
        }
        if (pagePrev) {
          pagePrev.disabled = page.page <= 1;
        }
        if (pageNext) {
          pageNext.disabled = page.page >= totalPages;
        }
        setPanelState("devices", items.length === 0 ? "empty" : "full");
        // 浏览树与设备表是两次取数：树挂了不该把已经取到的表格一起抹掉。
        return fetchJSON("/api/v1/catalog/tree", new URLSearchParams())
          .then(function (tree) {
            lastTree = tree;
            renderTree(tree);
          })
          .catch(function (err) {
            treeBody.textContent = "";
            var msg = el("p", "tree-empty", "浏览树取数失败（" + (err.code || "UNKNOWN") + "），设备表不受影响。");
            treeBody.appendChild(msg);
          });
      })
      .catch(function (err) {
        setPanelState("devices", "error");
        // 浏览树也是骨架 → 换成一句人话：一直转着的骨架会被当成「还在加载」，
        // 人会一直等下去，而实际上早就失败了。
        if (treeBody && treeBody.querySelector(".tree-row-skeleton")) {
          treeBody.textContent = "";
          treeBody.appendChild(el("p", "tree-empty", "浏览树取数失败（" + (err.code || "UNKNOWN") + "）。"));
        }
        if (errorDesc) {
          errorDesc.textContent = "";
          errorDesc.appendChild(document.createTextNode("错误码 "));
          errorDesc.appendChild(el("code", "code-chip", err.code || "UNKNOWN"));
          errorDesc.appendChild(document.createTextNode("：" + (err.message || "取数失败") + " 这一期不出闲置结论。"));
        }
        var service = document.getElementById("status-service");
        if (service) {
          service.textContent = "取数失败";
        }
      });
  }

  /* --- 渲染：维度基数 ---------------------------------------------------- */
  var DIM_LABEL = {
    dept: "科室",
    category: "设备类别",
    vendor: "厂商标识",
    metric: "指标名"
  };

  function renderCardinalityCards(report) {
    if (!cardinalityCards) {
      return;
    }
    var dims = report.dimensions || [];
    cardinalityCards.querySelectorAll(".metric-card").forEach(function (card) {
      var key = card.dataset.dimension;
      var dim = null;
      for (var i = 0; i < dims.length; i++) {
        if (dims[i].dimension === key) {
          dim = dims[i];
          break;
        }
      }
      var valueEl = card.querySelector(".metric-value");
      var footEl = card.querySelector(".metric-foot");
      if (!dim) {
        valueEl.textContent = "—";
        footEl.textContent = "较前一日 —";
        card.classList.remove("is-surge");
        return;
      }
      valueEl.textContent = String(dim.current);
      var delta = dim.delta || 0;
      var sign = delta > 0 ? "+" : "";
      footEl.textContent = "较前一日 " + sign + delta + "（前一日 " + dim.baseline + "）";
      footEl.title = dim.surge_reason || "同长窗口整体前移一日的基线窗口";
      card.classList.toggle("is-surge", !!dim.surge);
    });
  }

  function renderCardinality(report) {
    if (!cardinalityRows) {
      return;
    }
    cardinalityRows.textContent = "";
    var dims = report.dimensions || [];
    var total = 0;
    dims.forEach(function (dim) {
      (dim.values || []).forEach(function (v) {
        total++;
        var tr = document.createElement("tr");

        var tdDim = el("td");
        tdDim.appendChild(el("span", "cell-strong", dim.label || DIM_LABEL[dim.dimension] || dim.dimension));
        tr.appendChild(tdDim);

        var tdValue = el("td");
        var valueText = v.display || v.value;
        if (dim.surge) {
          tdValue.appendChild(badge(valueText, "badge-warning", dim.surge_reason || "该维度取值数异常暴涨"));
        } else {
          tdValue.appendChild(el("span", "cell-strong", valueText));
        }
        tr.appendChild(tdValue);

        tr.appendChild(el("td", "num", String(v.rows)));
        tr.appendChild(el("td", "num", String(v.devices)));

        var tdDelta = el("td");
        if (v.is_new) {
          tdDelta.appendChild(badge("新增", "badge-warning", "基线窗口里没有这个取值"));
        } else if (v.baseline_rows === 0) {
          tdDelta.appendChild(el("span", "cell-muted", "—"));
        } else {
          var d = (v.rows || 0) - (v.baseline_rows || 0);
          tdDelta.appendChild(el("span", d === 0 ? "cell-muted" : "cell-num", (d > 0 ? "+" : "") + d + " 行"));
        }
        tr.appendChild(tdDelta);

        // 联动：点取值跳到筛好的设备目录。
        var tdLink = el("td");
        var btn = el("button", "link-btn", "查看设备");
        btn.type = "button";
        btn.addEventListener("click", function () {
          gotoDevices(v.filter_key, v.value);
        });
        tdLink.appendChild(btn);
        tr.appendChild(tdLink);

        cardinalityRows.appendChild(tr);
      });
    });
    return total;
  }

  /* --- 渲染：采集中断 ---------------------------------------------------- */
  function renderInterruptions(report) {
    if (!interruptionRows) {
      return 0;
    }
    interruptionRows.textContent = "";
    var items = report.items || [];
    items.forEach(function (it) {
      var tr = document.createElement("tr");

      var tdDevice = el("td", "col-device");
      var stack = el("div", "cell-stack");
      stack.appendChild(el("span", "cell-strong", text(it.name)));
      stack.appendChild(el("span", "cell-sub", it.asset_no + (it.model ? " · " + it.model : "")));
      tdDevice.appendChild(stack);
      tr.appendChild(tdDevice);

      tr.appendChild(el("td", "col-dept", text(it.dept_name || it.dept_code)));

      tr.appendChild(el("td", "col-when", text(it.gap_start)));
      tr.appendChild(el("td", "col-when", text(it.gap_end)));
      tr.appendChild(el("td", "num", it.gap_days > 0 ? it.gap_days + " 天" : "—"));

      var tdVerdict = el("td");
      tdVerdict.appendChild(
        badge(VERDICT_TEXT[it.verdict] || it.verdict, VERDICT_CLASS[it.verdict] || "badge-warning", it.reason || "")
      );
      tr.appendChild(tdVerdict);

      tr.appendChild(el("td", "col-when", text(it.last_data_day)));
      interruptionRows.appendChild(tr);
    });
    return items.length;
  }

  function loadCardinality() {
    setPanelState("cardinality", "loading");
    return fetchJSON("/api/v1/cardinality", new URLSearchParams())
      .then(function (report) {
        renderCardinalityCards(report);
        var rows = renderCardinality(report) || 0;
        renderStats(report.stats);
        setPanelState("cardinality", rows === 0 ? "empty" : "full");
      })
      .catch(function (err) {
        setPanelState("cardinality", "error");
        if (cardinalityErrorDesc) {
          cardinalityErrorDesc.textContent = "";
          cardinalityErrorDesc.appendChild(document.createTextNode("错误码 "));
          cardinalityErrorDesc.appendChild(el("code", "code-chip", err.code || "UNKNOWN"));
          cardinalityErrorDesc.appendChild(document.createTextNode("：" + (err.message || "取数失败") + " 这一期不出基数结论。"));
        }
      });
  }

  function loadInterruptions() {
    setPanelState("interruptions", "loading");
    return fetchJSON("/api/v1/interruptions", new URLSearchParams())
      .then(function (report) {
        var rows = renderInterruptions(report) || 0;
        if (interruptionSummary) {
          interruptionSummary.textContent = summaryOfInterruptions(report);
        }
        renderStats(report.stats);
        setPanelState("interruptions", rows === 0 ? "empty" : "full");
      })
      .catch(function (err) {
        setPanelState("interruptions", "error");
        if (interruptionSummary) {
          interruptionSummary.textContent = "采集中断状态这一会儿取不到，先重试。";
        }
        if (interruptionErrorDesc) {
          interruptionErrorDesc.textContent = "";
          interruptionErrorDesc.appendChild(document.createTextNode("错误码 "));
          interruptionErrorDesc.appendChild(el("code", "code-chip", err.code || "UNKNOWN"));
          interruptionErrorDesc.appendChild(document.createTextNode("：" + (err.message || "取数失败") + " 这一期不出中断结论。"));
        }
      });
  }

  /* 摘要句与服务端给的口径一致（服务端是唯一真源，界面不另编一句）。 */
  function summaryOfInterruptions(report) {
    var total = report.total || 0;
    var silent = report.silent_devices || 0;
    if (total === 0) {
      if (silent > 0) {
        return "这一期没有「报过但停了」的设备；另有 " + silent + " 台在册设备从未上报（在设备目录里按「从未上报」筛）";
      }
      return "这一期没有采集中断的设备：所有在册设备的采集都在正常上报";
    }
    return "这一期 " + total + " 台在册设备的数据流停了（判定为数据不全，不出闲置结论）";
  }

  /* --- 三视图切换（路径即状态） ------------------------------------------ */
  var navItems = document.querySelectorAll("[data-view-target]");
  var VIEW_PATH = {
    devices: "/",
    hits: "/hits",
    cardinality: "/cardinality",
    interruptions: "/interruptions",
    pending: "/pending",
    ambiguity: "/ambiguity"
  };

  function viewFromPath(pathname) {
    if (pathname === "/cardinality") {
      return "cardinality";
    }
    if (pathname === "/interruptions") {
      return "interruptions";
    }
    if (pathname === "/hits") {
      return "hits";
    }
    if (pathname === "/pending") {
      return "pending";
    }
    if (pathname === "/ambiguity") {
      return "ambiguity";
    }
    return "devices";
  }

  function showView(name, push) {
    if (!document.querySelector('.view-panel[data-view="' + name + '"]')) {
      return;
    }
    app.dataset.view = name;
    navItems.forEach(function (item) {
      var active = item.dataset.viewTarget === name;
      item.classList.toggle("is-active", active);
      if (active) {
        item.setAttribute("aria-current", "page");
      } else {
        item.removeAttribute("aria-current");
      }
    });
    if (push) {
      window.history.pushState(null, "", urlForView(name));
    }
    load();
  }

  /* URL 是唯一的状态载体：每屏的筛选与排序都落在自己的路径上，
   * 刷新页面、把这页链接发给同事，看到的仍是同一屏。 */
  function urlForView(name) {
    var path = VIEW_PATH[name] || "/";
    var params = new URLSearchParams();
    if (name === "devices") {
      ["dept", "category", "status", "verdict", "ingest", "q"].forEach(function (key) {
        if (state[key]) {
          params.set(key, state[key]);
        }
      });
      if (state.sort !== "asset_no") {
        params.set("sort", state.sort);
      }
      if (state.order !== "asc") {
        params.set("order", state.order);
      }
      if (state.page > 1) {
        params.set("page", String(state.page));
      }
      if (state.page_size !== DEFAULT_PAGE_SIZE) {
        params.set("page_size", String(state.page_size));
      }
    } else if (name === "hits") {
      ["verdict", "state", "q"].forEach(function (key) {
        if (hitState[key]) {
          params.set(key, hitState[key]);
        }
      });
      if (hitState.page > 1) {
        params.set("page", String(hitState.page));
      }
    }
    if (state.token) {
      params.set("token", state.token);
    }
    var query = params.toString();
    return path + (query ? "?" + query : "");
  }

  /* 从维度基数跳到筛好的设备目录。 */
  function gotoDevices(filterKey, value) {
    if (!filterKey || !value) {
      showView("devices", true);
      return;
    }
    var patch = { page: 1 };
    if (filterKey === "q") {
      patch.q = value;
    } else {
      patch[filterKey] = value;
    }
    // 先清掉互斥的筛选，免得跳过去看到的还是上一屏的旧条件。
    if (filterKey !== "q") {
      patch.q = "";
    }
    if (filterKey !== "dept") {
      patch.dept = "";
    }
    if (filterKey !== "category") {
      patch.category = "";
    }
    state.status = "";
    state.verdict = "";
    state.ingest = "";
    Object.keys(patch).forEach(function (key) {
      state[key] = patch[key];
    });
    showView("devices", true);
    syncControls();
  }

  navItems.forEach(function (item) {
    item.addEventListener("click", function () {
      showView(item.dataset.viewTarget, true);
    });
  });

  window.addEventListener("popstate", function () {
    var view = viewFromPath(window.location.pathname);
    app.dataset.view = view;
    navItems.forEach(function (item) {
      var active = item.dataset.viewTarget === view;
      item.classList.toggle("is-active", active);
      if (active) {
        item.setAttribute("aria-current", "page");
      } else {
        item.removeAttribute("aria-current");
      }
    });
    load();
  });

  /* --- 主题切换：深色默认，浅色为独立令牌组 ------------------------------ */
  var themeToggle = document.getElementById("theme-toggle");
  var themeLabel = themeToggle ? themeToggle.querySelector(".btn-text") : null;

  function applyTheme(theme) {
    document.documentElement.dataset.theme = theme;
    if (themeLabel) {
      themeLabel.textContent = theme === "light" ? "深色" : "浅色";
    }
  }

  try {
    var saved = window.localStorage.getItem("dur-theme");
    if (saved === "light" || saved === "dark") {
      applyTheme(saved);
    }
  } catch (err) {
    /* 浏览器禁用本地存储时忽略：主题切换仍然可用，只是不记忆 */
  }

  if (themeToggle) {
    themeToggle.addEventListener("click", function () {
      var next = document.documentElement.dataset.theme === "light" ? "dark" : "light";
      applyTheme(next);
      try {
        window.localStorage.setItem("dur-theme", next);
      } catch (err) {
        /* 同上 */
      }
    });
  }

  /* --- 刷新：重取设备目录，并按 /healthz 更新服务状态 -------------------- */
  var refreshBtn = document.getElementById("refresh");
  var serviceValue = document.getElementById("status-service");

  if (refreshBtn) {
    refreshBtn.addEventListener("click", function () {
      refreshBtn.disabled = true;
      window
        .fetch("/healthz", { cache: "no-store" })
        .then(function (resp) {
          return resp.json();
        })
        .then(function (data) {
          if (serviceValue) {
            serviceValue.textContent = data.status === "ok" ? "运行中" : "异常";
            serviceValue.title = "校验于 " + (data.time || "");
          }
        })
        .catch(function () {
          if (serviceValue) {
            serviceValue.textContent = "不可达";
          }
        })
        .finally(function () {
          refreshBtn.disabled = false;
          load();
        });
    });
  }

  /* --- 推流：事实到达 / 命中产生 → 自动重取 ------------------------------ */
  function subscribe() {
    if (!window.EventSource) {
      return;
    }
    var params = new URLSearchParams();
    if (state.token) {
      params.set("token", state.token);
    }
    var query = params.toString();
    var source = new EventSource("/api/v1/events" + (query ? "?" + query : ""));
    var refresh = function () {
      load();
    };
    source.addEventListener("fact.arrived", refresh);
    source.addEventListener("hit.created", refresh);
    source.addEventListener("ingest.failed", refresh);
    // 派单结果：派出去没有、有没有被上游拒 —— 实时回显，不用手动刷新。
    source.addEventListener("dispatch.result", function (ev) {
      var data = {};
      try {
        data = JSON.parse(ev.data);
      } catch (err) {
        data = {};
      }
      if (data.code) {
        showToast("error", "派单未成功", data.code);
      } else {
        tellDispatchSuccess(data.ticket_no, "工单号 " + data.ticket_no);
      }
      refresh();
    });
  }


  /* --- 命中项：列表、证据抽屉、确认与派单 -------------------------------
   *
   * 这一屏是本产品自己那一下：点一条判定，右栏摊开它的原始流水行与命中的
   * 规则条款原文；确认派单也在这一屏完成。
   *
   * 五条纪律：
   *
   *  1. **口径不重算**：结论、基线、阈值、条款原文全部来自服务端算好的
   *     那一份，界面只负责显示。
   *  2. **人工确认是唯一入口**：没填确认人就不发外呼；驳回必须写原因。
   *  3. **破坏性操作二次确认**：派单、驳回、确认绑定、裁决都过一道模态，
   *     不用浏览器原生 confirm（那个既没样式，也没法校验必填项）。
   *  4. **失败不装成成功**：写操作失败弹提示条并保留界面原状。
   *  5. **键盘可达**：Esc 关抽屉与模态，焦点关掉后回到触发它的那一行。
   */
  var hitState = { verdict: "", state: "", q: "", page: 1, page_size: DEFAULT_PAGE_SIZE };
  var hitRowsBody = document.getElementById("hit-rows");
  var hitSearch = document.getElementById("hit-search");
  var hitCount = document.getElementById("hit-count");
  var hitFootCount = document.getElementById("hit-foot-count");
  var hitPageIndicator = document.getElementById("hit-page-indicator");
  var hitPagePrev = document.getElementById("hit-page-prev");
  var hitPageNext = document.getElementById("hit-page-next");
  var hitErrorDesc = document.getElementById("hit-error-desc");
  var drawer = document.getElementById("drawer");
  var drawerBody = document.getElementById("drawer-body");
  var drawerClose = document.getElementById("drawer-close");
  var modal = document.getElementById("modal");
  var modalTitle = document.getElementById("modal-title");
  var modalDesc = document.getElementById("modal-desc");
  var modalBody = document.getElementById("modal-body");
  var modalConfirm = document.getElementById("modal-confirm");
  var modalCancel = document.getElementById("modal-cancel");
  var toastStack = document.getElementById("toasts");
  var pendingList = document.getElementById("pending-list");
  var pendingSummary = document.getElementById("pending-summary");
  var pendingErrorDesc = document.getElementById("pending-error-desc");
  var ambiguityList = document.getElementById("ambiguity-list");
  var ambiguitySummary = document.getElementById("ambiguity-summary");
  var ambiguityErrorDesc = document.getElementById("ambiguity-error-desc");

  // 抽屉的触发元素：关掉抽屉后焦点回到它身上（键盘用户不能丢焦点）。
  var drawerTrigger = null;
  // 当前抽屉里的那条判定（确认 / 驳回都要用它）。
  var currentHit = null;
  // 模态的确认回调。
  var modalOnConfirm = null;
  // 模态打开前的焦点（关掉后还回去）。
  var modalPrevFocus = null;
  // 已经提示过的工单号：SSE 与接口响应会各报一次，同一张单只提示一次。
  var toldTickets = {};

  /* 派单成功提示一次：谁先到谁提示，后到的那条把提示补全（带确认人）。 */
  function tellDispatchSuccess(ticketNo, detail) {
    if (!ticketNo) {
      return;
    }
    var rec = toldTickets[ticketNo];
    if (rec) {
      if (detail && rec.node) {
        var node = rec.node.querySelector(".toast-detail");
        if (node) {
          node.textContent = detail;
        }
      }
      return;
    }
    var node = showToast("success", "工单已派出", detail || "工单号 " + ticketNo);
    toldTickets[ticketNo] = { node: node };
  }

  var DISPATCH_TEXT = {
    pending: "待确认",
    dispatched: "已派单",
    dismissed: "已驳回"
  };
  var DISPATCH_CLASS = {
    pending: "badge-warning",
    dispatched: "badge-success",
    dismissed: "badge-neutral"
  };

  /* --- 命中项：状态读写 -------------------------------------------------- */
  function readHitState() {
    var raw = new URLSearchParams(window.location.search);
    if (window.location.pathname !== "/hits") {
      return;
    }
    ["verdict", "state", "q"].forEach(function (key) {
      var v = raw.get(key);
      if (v !== null) {
        hitState[key] = v;
      }
    });
    var page = parseInt(raw.get("page"), 10);
    if (page > 0) {
      hitState.page = page;
    }
  }

  function syncHitControls() {
    document.querySelectorAll(".filter-chip[data-hit-filter]").forEach(function (chip) {
      var key = chip.dataset.hitFilter;
      chip.classList.toggle("is-active", hitState[key] === chip.dataset.value);
    });
    if (hitSearch && hitSearch.value !== hitState.q) {
      hitSearch.value = hitState.q;
    }
  }

  function setHitState(patch) {
    Object.keys(patch).forEach(function (key) {
      hitState[key] = patch[key];
    });
    window.history.replaceState(null, "", urlForView("hits"));
    syncHitControls();
    loadHits();
  }

  /* --- 渲染：命中项列表 -------------------------------------------------- */
  function renderHits(items) {
    hitRowsBody.textContent = "";
    items.forEach(function (h) {
      var tr = document.createElement("tr");

      var tdDevice = el("td", "col-device");
      var stack = el("div", "cell-stack");
      // 整行可点，但键盘走的是这个按钮：行本身不做交互元素。
      var openBtn = el("button", "link-btn link-btn-strong", text(h.device_name));
      openBtn.type = "button";
      openBtn.addEventListener("click", function (ev) {
        openDrawer(h, openBtn);
      });
      stack.appendChild(openBtn);
      stack.appendChild(el("span", "cell-sub", h.asset_no + (h.device_code ? " · " + h.device_code : "")));
      tdDevice.appendChild(stack);
      tr.appendChild(tdDevice);

      tr.appendChild(el("td", "col-dept", text(h.dept_name || h.dept_code)));

      var tdVerdict = el("td");
      tdVerdict.appendChild(
        badge(VERDICT_TEXT[h.verdict] || h.verdict, VERDICT_CLASS[h.verdict] || "badge-neutral", h.reason || "")
      );
      tr.appendChild(tdVerdict);

      // 「数据不全」与「绑定歧义」这两类结论没有可信的近期日均 ——
      // 那个 0.00 是「没采到数」，不是「一次没用」。摆出来会误导。
      var judged = h.verdict === "idle" || h.verdict === "not_idle";
      tr.appendChild(el("td", "num", judged ? num(h.recent_avg) : "—"));
      tr.appendChild(el("td", "num", judged ? num(h.baseline_value) : "—"));
      tr.appendChild(el("td", "num", h.threshold ? num(h.threshold) : "—"));

      // 规则集版本：结论是哪一版口径算出来的，必须一眼看到。
      tr.appendChild(el("td", "col-when", h.rule_set_version ? h.rule_set_version : "窄口径直算"));

      var tdState = el("td");
      var stateKey = h.dispatch_state || "pending";
      var stateTitle = h.ticket_no ? "工单号 " + h.ticket_no : "";
      if (h.dismiss_reason) {
        stateTitle = "驳回原因：" + h.dismiss_reason;
      }
      tdState.appendChild(
        badge(DISPATCH_TEXT[stateKey] || stateKey, DISPATCH_CLASS[stateKey] || "badge-neutral", stateTitle)
      );
      tr.appendChild(tdState);

      var refs = h.evidence_row_refs || [];
      var tdRefs = el("td", "num");
      var refsNode = el("span", "cell-num", refs.length ? String(refs.length) : "0");
      if (h.evidence_truncated) {
        // 截断条数放在悬停说明里：表格每行只留一个数，行高才齐。
        refsNode.title = "已列 " + refs.length + " 条，另有 " + h.evidence_truncated + " 条超出上限未列出";
      }
      tdRefs.appendChild(refsNode);
      tr.appendChild(tdRefs);

      // 整行点开抽屉（鼠标便利；键盘走上面的按钮）。
      tr.addEventListener("click", function (ev) {
        if (ev.target.closest("button")) {
          return;
        }
        openDrawer(h, tr);
      });

      hitRowsBody.appendChild(tr);
    });
    return items.length;
  }

  function loadHits() {
    setPanelState("hits", "loading");
    var params = new URLSearchParams();
    params.set("page", String(hitState.page));
    params.set("page_size", String(hitState.page_size));
    ["verdict", "state"].forEach(function (key) {
      if (hitState[key]) {
        params.set(key, hitState[key]);
      }
    });
    return fetchJSON("/api/v1/hits", params)
      .then(function (body) {
        var items = body.items || [];
        // 搜索在本地做：命中项一期只有几十条，服务端不必再排一遍。
        if (hitState.q) {
          var needle = hitState.q.toLowerCase();
          items = items.filter(function (h) {
            return [h.device_name, h.asset_no, h.device_code, h.dept_name, h.dept_code]
              .some(function (v) {
                return v && String(v).toLowerCase().indexOf(needle) >= 0;
              });
          });
        }
        renderHits(items);
        renderStats(body.stats);
        var page = body.page || {};
        var total = page.total || 0;
        var totalPages = page.total_pages || 1;
        if (hitCount) {
          hitCount.textContent = "共 " + total + " 条";
        }
        if (hitFootCount) {
          hitFootCount.textContent = "共 " + total + " 条 · 每页 " + (page.page_size || 50) + " 条";
        }
        if (hitPageIndicator) {
          hitPageIndicator.textContent = (page.page || 1) + " / " + totalPages;
        }
        if (hitPagePrev) {
          hitPagePrev.disabled = (page.page || 1) <= 1;
        }
        if (hitPageNext) {
          hitPageNext.disabled = (page.page || 1) >= totalPages;
        }
        setPanelState("hits", items.length === 0 ? "empty" : "full");
        updateBadge("badge-hits", body.stats ? body.stats.hits : null);
        // 待处理两处的条数也顺手刷新（侧边栏徽标）。
        return refreshQueueBadges();
      })
      .catch(function (err) {
        setPanelState("hits", "error");
        if (hitErrorDesc) {
          hitErrorDesc.textContent = "";
          hitErrorDesc.appendChild(document.createTextNode("错误码 "));
          hitErrorDesc.appendChild(el("code", "code-chip", err.code || "UNKNOWN"));
          hitErrorDesc.appendChild(document.createTextNode("：" + (err.message || "取数失败") + " 这一期不出闲置结论。"));
        }
      });
  }

  /* --- 证据抽屉 ---------------------------------------------------------- */
  function openDrawer(hit, trigger) {
    currentHit = hit;
    drawerTrigger = trigger || null;
    app.dataset.drawer = "open";
    drawerBody.textContent = "";
    drawerBody.appendChild(el("p", "drawer-loading", "正在取这一条的原始流水行…"));
    fetchJSON("/api/v1/evidence", new URLSearchParams({ device: hit.device_code }))
      .then(function (bundle) {
        renderDrawer(bundle);
        if (drawer) {
          drawer.focus();
        }
      })
      .catch(function (err) {
        drawerBody.textContent = "";
        drawerBody.appendChild(el("p", "drawer-error",
          "取证据失败（" + (err.code || "UNKNOWN") + "）：" + (err.message || "")));
      });
  }

  function closeDrawer() {
    app.dataset.drawer = "closed";
    currentHit = null;
    if (drawerTrigger && drawerTrigger.focus) {
      drawerTrigger.focus();
    }
    drawerTrigger = null;
  }

  function renderDrawer(bundle) {
    var hit = bundle.hit || currentHit || {};
    drawerBody.textContent = "";

    // 结论
    var secHit = el("section", "drawer-section");
    secHit.appendChild(el("p", "drawer-eyebrow", "结论"));
    secHit.appendChild(el("h3", "drawer-device", text(hit.device_name)));
    secHit.appendChild(el("p", "drawer-sub",
      text(hit.asset_no) + (hit.device_code ? " · 厂商编号 " + hit.device_code : "") +
      (hit.dept_name ? " · " + hit.dept_name : "")));

    var metricRow = el("div", "drawer-metrics");
    [
      ["近期日均", num(hit.recent_avg)],
      ["同期基线", num(hit.baseline_value)],
      ["阈值", hit.threshold ? num(hit.threshold) : "—"],
      ["规则集版本", hit.rule_set_version || "窄口径直算"]
    ].forEach(function (pair) {
      var cell = el("div", "drawer-metric");
      cell.appendChild(el("p", "drawer-metric-label", pair[0]));
      cell.appendChild(el("p", "drawer-metric-value", pair[1]));
      metricRow.appendChild(cell);
    });
    secHit.appendChild(metricRow);
    if (hit.reason) {
      secHit.appendChild(el("p", "drawer-reason", hit.reason));
    }
    drawerBody.appendChild(secHit);

    // 判定依据
    var secBasis = el("section", "drawer-section");
    secBasis.appendChild(el("p", "drawer-eyebrow", "判定依据"));
    var basis = el("dl", "basis-list");
    basis.appendChild(basisRow("规则", (hit.basis_id ? hit.basis_id + " · " : "") + text(hit.basis_title)));
    if (hit.basis_expr) {
      basis.appendChild(basisRow("表达式", hit.basis_expr, "code"));
    }
    if (hit.basis_source) {
      basis.appendChild(basisRow("条款出处", hit.basis_source));
    }
    if (hit.basis_quote) {
      basis.appendChild(basisRow("条款原文", hit.basis_quote, "quote"));
    }
    basis.appendChild(basisRow("窗口", text(hit.window_start) + " ~ " + text(hit.window_end)));
    if (hit.baseline_window_start) {
      basis.appendChild(basisRow("基线窗口", text(hit.baseline_window_start) + " ~ " + text(hit.baseline_window_end)));
    }
    secBasis.appendChild(basis);
    drawerBody.appendChild(secBasis);

    // 原始流水行
    var secEvidence = el("section", "drawer-section");
    var lines = bundle.lines || [];
    secEvidence.appendChild(el("p", "drawer-eyebrow", "原始流水行（" + lines.length + " 条）"));
    if (lines.length === 0) {
      secEvidence.appendChild(el("p", "drawer-empty", "这一条没有可点回的原始流水行。"));
    } else {
      var list = el("ol", "evidence-list");
      lines.forEach(function (line) {
        var item = el("li", "evidence-item");
        var head = el("div", "evidence-head");
        head.appendChild(el("span", "evidence-ref", line.ref));
        head.appendChild(el("span", "evidence-meta",
          text(line.ts) + " · " + text(line.window) + " · " + num(line.value)));
        item.appendChild(head);
        item.appendChild(el("code", "evidence-raw", line.raw_line));
        list.appendChild(item);
      });
      secEvidence.appendChild(list);
      if (bundle.truncated) {
        secEvidence.appendChild(el("p", "drawer-note", "另有 " + bundle.truncated + " 条证据行未列出（超出上限）。"));
      }
      if (bundle.deduped) {
        secEvidence.appendChild(el("p", "drawer-note", "另有 " + bundle.deduped + " 条重复投递已合并。"));
      }
    }
    drawerBody.appendChild(secEvidence);

    // 操作区
    var secActions = el("section", "drawer-section drawer-actions");
    var stateKey = hit.dispatch_state || "pending";
    if (stateKey === "dispatched") {
      secActions.appendChild(el("p", "drawer-note", "已派单：" + text(hit.ticket_no) + "（确认人 " + text(hit.confirmed_by) + "）"));
    } else if (stateKey === "dismissed") {
      secActions.appendChild(el("p", "drawer-note", "已驳回：" + text(hit.dismiss_reason) + "（" + text(hit.confirmed_by) + "）"));
    } else {
      var btnConfirm = el("button", "btn btn-primary");
      btnConfirm.type = "button";
      btnConfirm.appendChild(iconNode("i-send"));
      btnConfirm.appendChild(el("span", "btn-text", "确认派单"));
      if (hit.verdict !== "idle") {
        btnConfirm.disabled = true;
        btnConfirm.title = "只有闲置嫌疑的建议才能派单；这一条是 " + (VERDICT_TEXT[hit.verdict] || hit.verdict);
      } else if (!hit.rule_set_version) {
        btnConfirm.disabled = true;
        btnConfirm.title = "这一期是窄口径直算，没有规则集版本 —— 派单要走设备科书面选定的口径";
      }
      btnConfirm.addEventListener("click", function () {
        confirmHit(hit);
      });
      secActions.appendChild(btnConfirm);

      var btnDismiss = el("button", "btn");
      btnDismiss.type = "button";
      btnDismiss.appendChild(iconNode("i-circle-slash"));
      btnDismiss.appendChild(el("span", "btn-text", "忽略这条"));
      if (hit.verdict !== "idle") {
        btnDismiss.disabled = true;
        btnDismiss.title = "只有闲置嫌疑的建议才能忽略";
      }
      btnDismiss.addEventListener("click", function () {
        dismissHit(hit);
      });
      secActions.appendChild(btnDismiss);
    }
    drawerBody.appendChild(secActions);
  }

  // basisRow 依据表的一行（值可以是代码块或引文样式）。
  function basisRow(label, value, kind) {
    var wrap = document.createElement("div");
    wrap.className = "basis-row";
    wrap.appendChild(el("dt", "basis-label", label));
    var dd = el("dd", "basis-value");
    if (kind === "code") {
      dd.appendChild(el("code", "basis-code", value));
    } else if (kind === "quote") {
      dd.appendChild(el("p", "basis-quote", value));
    } else {
      dd.textContent = value;
    }
    wrap.appendChild(dd);
    return wrap;
  }

  // iconNode 造一个本地图标节点（emoji 一律不作图标）。
  function iconNode(name) {
    var svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
    svg.setAttribute("class", "icon");
    var use = document.createElementNS("http://www.w3.org/2000/svg", "use");
    use.setAttribute("href", "/static/icons/lucide.svg#" + name);
    svg.appendChild(use);
    return svg;
  }

  /* --- 提示条 ------------------------------------------------------------ */
  function showToast(kind, title, detail) {
    if (!toastStack) {
      return null;
    }
    var node = el("div", "toast toast-" + kind);
    node.setAttribute("role", kind === "error" ? "alert" : "status");
    var head = el("div", "toast-head");
    head.appendChild(iconNode(kind === "error" ? "i-circle-alert" : kind === "success" ? "i-check" : "i-info"));
    head.appendChild(el("p", "toast-title", title));
    node.appendChild(head);
    if (detail) {
      node.appendChild(el("p", "toast-detail", detail));
    }
    var closeBtn = el("button", "toast-close", "×");
    closeBtn.type = "button";
    closeBtn.setAttribute("aria-label", "关闭提示");
    closeBtn.addEventListener("click", function () {
      node.remove();
    });
    node.appendChild(closeBtn);
    toastStack.appendChild(node);
    window.setTimeout(function () {
      node.remove();
    }, 6000);
    return node;
  }

  /* --- 模态：确认 / 驳回 / 确认绑定 / 裁决 -------------------------------- */
  function openModal(opts) {
    modalPrevFocus = document.activeElement;
    modalTitle.textContent = opts.title;
    modalDesc.textContent = opts.desc || "";
    modalBody.textContent = "";

    var byWrap = el("div", "field");
    var byLabel = el("label", "field-label", "确认人");
    byLabel.setAttribute("for", "modal-by");
    var byInput = document.createElement("input");
    byInput.type = "text";
    byInput.id = "modal-by";
    byInput.className = "field-input";
    byInput.placeholder = "如：设备科 李工";
    byInput.autocomplete = "off";
    byWrap.appendChild(byLabel);
    byWrap.appendChild(byInput);
    modalBody.appendChild(byWrap);

    var reasonInput = null;
    if (opts.reasonLabel) {
      var rWrap = el("div", "field");
      var rLabel = el("label", "field-label", opts.reasonLabel);
      rLabel.setAttribute("for", "modal-reason");
      reasonInput = document.createElement("textarea");
      reasonInput.id = "modal-reason";
      reasonInput.className = "field-input field-textarea";
      reasonInput.rows = 3;
      reasonInput.placeholder = opts.reasonPlaceholder || "";
      rWrap.appendChild(rLabel);
      rWrap.appendChild(reasonInput);
      if (opts.reasonRequired) {
        rWrap.appendChild(el("p", "field-hint", "必填：一句「不是闲置」三个月后没人能复核。"));
      }
      modalBody.appendChild(rWrap);
    }

    var onConfirm = opts.onConfirm;
    modalOnConfirm = function () {
      var by = byInput.value.trim();
      var reason = reasonInput ? reasonInput.value.trim() : "";
      if (!by) {
        showToast("error", "没填确认人", "处置必须能追到人");
        byInput.focus();
        return;
      }
      if (opts.reasonRequired && !reason) {
        showToast("error", "没填原因", opts.reasonLabel + "必填");
        reasonInput.focus();
        return;
      }
      closeModal();
      onConfirm(by, reason);
    };

    modal.hidden = false;
    byInput.focus();
  }

  function closeModal() {
    modal.hidden = true;
    modalOnConfirm = null;
    if (modalPrevFocus && modalPrevFocus.focus) {
      modalPrevFocus.focus();
    }
    modalPrevFocus = null;
  }

  /* --- 四个写操作 -------------------------------------------------------- */
  function confirmHit(hit) {
    openModal({
      title: "确认派单",
      desc: "确认后会真的发 ITSM 工单并回写台账状态。工单里带证据行与命中条款，不写违规问责字样。",
      reasonLabel: "建议动作",
      reasonPlaceholder: "如：核查该设备近期使用情况并反馈处置意见",
      onConfirm: function (by, action) {
        postJSON("/api/v1/hits/confirm", {
          device_code: hit.device_code,
          asset_no: hit.asset_no,
          rule_id: hit.rule_id,
          rule_set_version: hit.rule_set_version,
          window_start: hit.window_start,
          window_end: hit.window_end,
          threshold: hit.threshold,
          baseline_version: hit.baseline_version,
          baseline_algorithm: hit.baseline_algo,
          evidence: hit.evidence_row_refs || [],
          suggested_action: action || "核查该设备近期使用情况并反馈处置意见",
          confirmed_by: by
        })
          .then(function (res) {
            tellDispatchSuccess(res.ticket_no, "工单号 " + res.ticket_no + "（" + by + " 确认）");
            closeDrawer();
            loadHits();
          })
          .catch(function (err) {
            showToast("error", "派单失败", (err.code || "UNKNOWN") + " " + (err.message || ""));
          });
      }
    });
  }

  function dismissHit(hit) {
    openModal({
      title: "忽略这条建议",
      desc: "忽略不发工单，但会记进审计链：谁在什么时候凭什么忽略了哪一条。",
      reasonLabel: "忽略原因",
      reasonRequired: true,
      reasonPlaceholder: "如：设备调拨到放射科，本期不算闲置",
      onConfirm: function (by, reason) {
        postJSON("/api/v1/hits/dismiss", {
          device_code: hit.device_code,
          asset_no: hit.asset_no,
          rule_id: hit.rule_id,
          rule_set_version: hit.rule_set_version,
          window_start: hit.window_start,
          window_end: hit.window_end,
          reason: reason,
          by: by
        })
          .then(function (res) {
            showToast("success", "已忽略", "理由：" + res.reason + "（审计链第 " + res.audit_seq + " 条）");
            closeDrawer();
            loadHits();
          })
          .catch(function (err) {
            showToast("error", "忽略失败", (err.code || "UNKNOWN") + " " + (err.message || ""));
          });
      }
    });
  }

  function confirmBinding(code, assetNo, name) {
    openModal({
      title: "确认绑定",
      desc: "把厂商编号 " + code + " 绑到「" + name + "」（" + assetNo + "）。确认后这批流水并入该设备，下一轮的结论会重算。",
      reasonLabel: "核对依据",
      reasonPlaceholder: "如：核对铭牌与台账一致",
      onConfirm: function (by, note) {
        postJSON("/api/v1/pending/confirm", {
          vendor_code: code,
          asset_no: assetNo,
          by: by,
          note: note
        })
          .then(function (res) {
            showToast("success", "已确认绑定", code + " → " + res.asset_no + "（审计链第 " + res.audit_seq + " 条）");
            loadPending();
            refreshQueueBadges();
          })
          .catch(function (err) {
            showToast("error", "确认绑定失败", (err.code || "UNKNOWN") + " " + (err.message || ""));
          });
      }
    });
  }

  function adjudicate(code, assetNo, name) {
    openModal({
      title: "裁决歧义",
      desc: "把厂商编号 " + code + " 裁决到「" + name + "」（" + assetNo + "）。裁决前这批流水不属于任何设备；裁决后并入这一台，结论重算。",
      reasonLabel: "裁决依据",
      reasonPlaceholder: "如：核对科室与注册证，确认是 CT",
      onConfirm: function (by, note) {
        postJSON("/api/v1/ambiguity/adjudicate", {
          vendor_code: code,
          asset_no: assetNo,
          by: by,
          note: note
        })
          .then(function (res) {
            showToast("success", "已裁决", code + " → " + res.asset_no + "，并入 " + res.merged_rows + " 行（审计链第 " + res.audit_seq + " 条）");
            loadAmbiguity();
            refreshQueueBadges();
          })
          .catch(function (err) {
            showToast("error", "裁决失败", (err.code || "UNKNOWN") + " " + (err.message || ""));
          });
      }
    });
  }

  /* --- 写请求 ------------------------------------------------------------ */
  function postJSON(path, body) {
    var headers = { "Content-Type": "application/json" };
    if (state.token) {
      headers.Authorization = "Bearer " + state.token;
    }
    return window.fetch(apiUrl(path, new URLSearchParams()), {
      method: "POST",
      headers: headers,
      body: JSON.stringify(body),
      cache: "no-store"
    }).then(function (resp) {
      return resp.json().then(function (payload) {
        if (!resp.ok) {
          var err = new Error((payload && payload.error && payload.error.message) || "HTTP " + resp.status);
          err.code = (payload && payload.error && payload.error.code) || "HTTP_" + resp.status;
          throw err;
        }
        return payload;
      });
    });
  }

  /* --- 待绑定区 ---------------------------------------------------------- */
  function renderPending(payload) {
    if (!pendingList) {
      return 0;
    }
    pendingList.textContent = "";
    var items = payload.items || [];
    items.forEach(function (it) {
      var card = el("article", "queue-card");
      var head = el("header", "queue-head");
      var headText = el("div", "queue-head-text");
      headText.appendChild(el("h3", "queue-title", it.vendor_code));
      headText.appendChild(el("p", "queue-sub",
        it.row_count + " 行流水 · " + (it.resolution_reason || it.reason || "")));
      head.appendChild(headText);
      head.appendChild(badge("待确认", "badge-warning", it.reason || ""));
      card.appendChild(head);

      var list = el("ul", "candidate-list");
      (it.candidates || []).forEach(function (c) {
        list.appendChild(candidateItem(it.vendor_code, c, "pending"));
      });
      if (!it.candidates || it.candidates.length === 0) {
        list.appendChild(el("li", "candidate-empty", "没有候选设备：台账里找不到接近的机器，需要信息科补映射表。"));
      }
      card.appendChild(list);

      if (it.row_refs && it.row_refs.length) {
        card.appendChild(el("p", "queue-refs", "证据行：" + it.row_refs.slice(0, 5).join("、") +
          (it.row_refs.length > 5 ? " 等 " + it.row_refs.length + " 条" : "")));
      }
      pendingList.appendChild(card);
    });
    return items.length;
  }

  function loadPending() {
    setPanelState("pending", "loading");
    return fetchJSON("/api/v1/pending", new URLSearchParams())
      .then(function (payload) {
        var rows = renderPending(payload) || 0;
        if (pendingSummary) {
          pendingSummary.textContent = rows === 0
            ? "这一期没有待绑定的条目：厂商流水都能在台账里找到对应设备。"
            : "这一期 " + rows + " 个厂商编号对不上号，涉及 " + (payload.rows || 0) + " 行流水。确认之前这些流水不计入任何设备的结论。";
        }
        renderStats(payload.stats);
        setPanelState("pending", rows === 0 ? "empty" : "full");
        updateBadge("badge-pending", rows);
        refreshQueueBadges();
      })
      .catch(function (err) {
        setPanelState("pending", "error");
        if (pendingSummary) {
          pendingSummary.textContent = "待绑定区这一会儿取不到，先重试。";
        }
        if (pendingErrorDesc) {
          pendingErrorDesc.textContent = "";
          pendingErrorDesc.appendChild(document.createTextNode("错误码 "));
          pendingErrorDesc.appendChild(el("code", "code-chip", err.code || "UNKNOWN"));
          pendingErrorDesc.appendChild(document.createTextNode("：" + (err.message || "取数失败") + " 这一期不出待绑定结论。"));
        }
      });
  }

  /* --- 歧义队列 ---------------------------------------------------------- */
  function renderAmbiguity(payload) {
    if (!ambiguityList) {
      return 0;
    }
    ambiguityList.textContent = "";
    var items = payload.items || [];
    items.forEach(function (it) {
      var card = el("article", "queue-card");
      var head = el("header", "queue-head");
      var headText = el("div", "queue-head-text");
      headText.appendChild(el("h3", "queue-title", it.vendor_code));
      headText.appendChild(el("p", "queue-sub",
        it.row_count + " 行流水 · " + (it.reason || "")));
      head.appendChild(headText);
      head.appendChild(badge(it.adjudicated ? "已裁决" : "待裁决",
        it.adjudicated ? "badge-success" : "badge-warning",
        it.adjudicated ? "裁决人 " + it.adjudicated_by : ""));
      card.appendChild(head);

      var list = el("ul", "candidate-list");
      (it.candidates || []).forEach(function (c) {
        list.appendChild(candidateItem(it.vendor_code, c, "ambiguity"));
      });
      card.appendChild(list);

      if (it.adjudicated) {
        card.appendChild(el("p", "queue-refs", "已裁决到 " + it.adjudicated_asset_no + "（" + it.adjudicated_by + " · " + it.adjudicated_at + "）"));
      }
      ambiguityList.appendChild(card);
    });
    return items.length;
  }

  function loadAmbiguity() {
    setPanelState("ambiguity", "loading");
    return fetchJSON("/api/v1/ambiguity", new URLSearchParams())
      .then(function (payload) {
        var rows = renderAmbiguity(payload) || 0;
        if (ambiguitySummary) {
          ambiguitySummary.textContent = rows === 0
            ? "这一期没有待裁决的歧义。"
            : "这一期 " + rows + " 个厂商编号命中了多台设备，涉及 " + (payload.rows || 0) + " 行流水；待裁决 " + (payload.pending || 0) + " 个。";
        }
        renderStats(payload.stats);
        setPanelState("ambiguity", rows === 0 ? "empty" : "full");
        updateBadge("badge-ambiguity", payload.pending || 0);
        refreshQueueBadges();
      })
      .catch(function (err) {
        setPanelState("ambiguity", "error");
        if (ambiguitySummary) {
          ambiguitySummary.textContent = "歧义队列这一会儿取不到，先重试。";
        }
        if (ambiguityErrorDesc) {
          ambiguityErrorDesc.textContent = "";
          ambiguityErrorDesc.appendChild(document.createTextNode("错误码 "));
          ambiguityErrorDesc.appendChild(el("code", "code-chip", err.code || "UNKNOWN"));
          ambiguityErrorDesc.appendChild(document.createTextNode("：" + (err.message || "取数失败") + " 这一期不出歧义结论。"));
        }
      });
  }

  // candidateItem 一个候选设备行（带理由与操作按钮）。
  function candidateItem(code, c, mode) {
    var item = el("li", "candidate");
    var main = el("div", "candidate-main");
    main.appendChild(el("span", "candidate-name", text(c.name)));
    main.appendChild(el("span", "candidate-sub",
      text(c.asset_no) + (c.model ? " · " + c.model : "") + (c.dept_name ? " · " + c.dept_name : "")));
    if (c.reason) {
      main.appendChild(el("p", "candidate-reason", c.reason));
    }
    if (c.matched_dims && c.matched_dims.length) {
      main.appendChild(el("p", "candidate-dims", "命中维度：" + c.matched_dims.join(" / ")));
    }
    item.appendChild(main);

    var btn = el("button", "btn btn-primary btn-sm");
    btn.type = "button";
    btn.appendChild(iconNode(mode === "pending" ? "i-file-check" : "i-shield-check"));
    btn.appendChild(el("span", "btn-text", mode === "pending" ? "确认绑定" : "选定这台"));
    btn.addEventListener("click", function () {
      if (mode === "pending") {
        confirmBinding(code, c.asset_no, c.name);
      } else {
        adjudicate(code, c.asset_no, c.name);
      }
    });
    item.appendChild(btn);
    return item;
  }

  /* --- 侧边栏徽标 ------------------------------------------------------- */
  function updateBadge(id, value) {
    var node = document.getElementById(id);
    if (!node || value === null || value === undefined) {
      return;
    }
    node.textContent = String(value);
    node.classList.toggle("is-alert", value > 0);
  }

  // refreshQueueBadges 刷新命中项、待绑定区与歧义队列的条数徽标。
  //
  // 三处共用同一期快照：徽标上的数与列表里的条数必须对得上。
  function refreshQueueBadges() {
    return Promise.all([
      fetchJSON("/api/v1/hits", new URLSearchParams({ page_size: "1" })).catch(function () { return null; }),
      fetchJSON("/api/v1/pending", new URLSearchParams()).catch(function () { return null; }),
      fetchJSON("/api/v1/ambiguity", new URLSearchParams()).catch(function () { return null; })
    ]).then(function (results) {
      if (results[0] && results[0].stats) {
        updateBadge("badge-hits", results[0].stats.hits);
      }
      if (results[1]) {
        updateBadge("badge-pending", results[1].total || 0);
      }
      if (results[2]) {
        updateBadge("badge-ambiguity", results[2].pending || 0);
      }
    });
  }


  /* --- 新增控件的事件绑定 ------------------------------------------------ */
  document.querySelectorAll(".filter-chip[data-hit-filter]").forEach(function (chip) {
    chip.addEventListener("click", function () {
      var patch = { page: 1 };
      patch[chip.dataset.hitFilter] = chip.dataset.value;
      setHitState(patch);
    });
  });

  if (hitSearch) {
    var hitTimer = null;
    hitSearch.addEventListener("input", function () {
      window.clearTimeout(hitTimer);
      hitTimer = window.setTimeout(function () {
        setHitState({ q: hitSearch.value.trim(), page: 1 });
      }, 250);
    });
  }

  if (hitPagePrev) {
    hitPagePrev.addEventListener("click", function () {
      if (hitState.page > 1) {
        setHitState({ page: hitState.page - 1 });
      }
    });
  }
  if (hitPageNext) {
    hitPageNext.addEventListener("click", function () {
      setHitState({ page: hitState.page + 1 });
    });
  }

  [
    ["hit-empty-retry", loadHits],
    ["hit-error-retry", loadHits],
    ["pending-reload", loadPending],
    ["pending-empty-retry", loadPending],
    ["pending-error-retry", loadPending],
    ["ambiguity-reload", loadAmbiguity],
    ["ambiguity-empty-retry", loadAmbiguity],
    ["ambiguity-error-retry", loadAmbiguity]
  ].forEach(function (pair) {
    var node = document.getElementById(pair[0]);
    if (node) {
      node.addEventListener("click", function () {
        pair[1]();
      });
    }
  });

  if (drawerClose) {
    drawerClose.addEventListener("click", function () {
      closeDrawer();
    });
  }

  if (modalConfirm) {
    modalConfirm.addEventListener("click", function () {
      if (modalOnConfirm) {
        modalOnConfirm();
      }
    });
  }
  if (modalCancel) {
    modalCancel.addEventListener("click", function () {
      closeModal();
    });
  }
  if (modal) {
    // 点遮罩空白处关闭模态（点在模态本体上不关）。
    modal.addEventListener("click", function (ev) {
      if (ev.target === modal) {
        closeModal();
      }
    });
  }

  // 键盘可达：Esc 关闭模态或抽屉；抽屉关掉后焦点回到触发它的那一行。
  document.addEventListener("keydown", function (ev) {
    if (ev.key !== "Escape") {
      return;
    }
    if (modal && !modal.hidden) {
      ev.preventDefault();
      closeModal();
      return;
    }
    if (app.dataset.drawer === "open") {
      ev.preventDefault();
      closeDrawer();
    }
  });

  /* --- 启动 -------------------------------------------------------------- */
  readState();
  readHitState();
  syncControls();
  syncHitControls();
  // 路径即视图：/ 是设备目录，/cardinality 是维度基数，/interruptions 是
  // 采集中断。直接打开链接与点侧边栏切过去是同一屏。
  // showView 内部会取一次数，这里不再重复取。
  showView(viewFromPath(window.location.pathname), false);
  subscribe();
})();
