<script setup lang="ts">
import {
  computed,
  defineAsyncComponent,
  nextTick,
  onMounted,
  onUnmounted,
  ref,
  shallowRef,
  watch,
} from "vue";
import {
  Activity,
  ArrowDownLeft,
  ArrowUpRight,
  Cctv,
  ChevronLeft,
  ChevronRight,
  CircleHelp,
  Copy,
  Cpu,
  Grid2x2,
  HardDrive,
  LayoutDashboard,
  Link2,
  ListVideo,
  Monitor,
  Moon,
  Network,
  Play,
  Radio,
  RefreshCw,
  Search,
  Settings2,
  Server,
  Square,
  Sun,
  Users,
  Video,
  X,
} from "@lucide/vue";
import {
  address,
  codecName,
  codecs,
  bitrate,
  jtRoute,
  videoRecovery,
  isPS,
  loss,
  entryName,
  measureRates,
  type Connection,
  duration,
  protocol,
  resolution,
  time,
  traffic,
  type Status,
  type Point,
  type Stream,
} from "./data";
import PathDiagnostics from "./PathDiagnostics.vue";
import ProtocolSummary from "./ProtocolSummary.vue";
import Trend from "./Trend.vue";
import Player from "./Player.vue";

const ConfigPanel = defineAsyncComponent(() => import("./ConfigPanel.vue"));
const MediaPanel = defineAsyncComponent(() => import("./MediaPanel.vue"));
const mediaPanel = ref<InstanceType<typeof MediaPanel>>();
const control = ref(false),
  playback = ref(false);
const GBPanel = defineAsyncComponent(() => import("./GBPanel.vue"));
const configPanel = ref<InstanceType<typeof ConfigPanel>>();
const nav = [
  { id: "overview", label: "概览", title: "系统概览", icon: LayoutDashboard },
  { id: "streams", label: "直播流", title: "直播流", icon: ListVideo },
  { id: "gb28181", label: "国标收流", title: "国标收流", icon: Cctv },
  { id: "senders", label: "级联发送", title: "级联发送", icon: ArrowUpRight },
  { id: "recordings", label: "录像管理", title: "录像管理", icon: HardDrive },
  { id: "preview", label: "直播预览", title: "直播预览", icon: Grid2x2 },
  { id: "connections", label: "连接管理", title: "连接管理", icon: Network },
  { id: "config", label: "配置管理", title: "配置管理", icon: Settings2 },
];
const hash = ref(location.hash.slice(1));
const page = computed(() => nav.find((n) => n.id === hash.value) || nav[0]);
const home = computed(() => page.value.id === "overview");
const search = ref("");
const filter = ref("全部");
const offset = ref(0);
const tiles = ref(4);
const chosen = ref("");
const size = computed(() => (page.value.id === "preview" ? tiles.value : 10));
const dashboard = shallowRef<Status>();
const canKick = ref(false);
const canManageGB = ref(false);
const now = ref(Date.now());
const last = computed(() => dashboard.value?.history.at(-1));
const busy = ref(false);
const failure = ref("");
const dark = ref(localStorage.getItem("mtx-dark") === "true");
const diagnostics = ref<InstanceType<typeof PathDiagnostics>>();
const dialog = ref<HTMLDialogElement>();
const linkName = ref("");
const host = location.hostname;
const toast = ref("");
let timer: number;
let clock: number;
let toastTimer: number;
let pending: AbortController | undefined;
let refreshQueued = false;
function refreshSessions() {
  if (busy.value) refreshQueued = true;
  else void refresh();
}
async function refresh() {
  if (busy.value) return;
  busy.value = true;
  pending = new AbortController();
  const timeout = window.setTimeout(() => pending?.abort(), 10000);
  try {
    const res = await fetch("/status", {
      signal: pending.signal,
      cache: "no-store",
    });
    if (res.status === 401 || res.status === 403) {
      dashboard.value = undefined;
      dialog.value?.close();
      failure.value = "没有访问权限，请重新登录";
      return;
    }
    if (!res.ok) throw new Error(String(res.status));
    const data: Status = await res.json();
    control.value = res.headers.has("X-MediaMTX-Control");
    playback.value = res.headers.has("X-MediaMTX-Playback");
    canKick.value = res.headers.get("X-MediaMTX-Can-Kick") === "1";
    canManageGB.value =
      res.headers.get("X-MediaMTX-Can-Manage-GB28181") === "1";
    measureRates(dashboard.value, data);
    dashboard.value = data;
    now.value = Date.now();
    failure.value = "";
  } catch {
    failure.value = "无法连接服务器，正在重试";
  } finally {
    window.clearTimeout(timeout);
    busy.value = false;
    if (refreshQueued) {
      refreshQueued = false;
      void refresh();
    }
  }
}
function hashChanged() {
  if (
    page.value.id === "config" &&
    location.hash !== "#config" &&
    configPanel.value?.canLeave() === false
  ) {
    history.replaceState(null, "", "#config");
    return;
  }
  hash.value = location.hash.slice(1);
  search.value = "";
  filter.value = "全部";
  offset.value = 0;
  if (hash.value !== "preview") chosen.value = "";
  window.scrollTo(0, 0);
}
watch(dark, (v) => localStorage.setItem("mtx-dark", String(v)));
onMounted(() => {
  void refresh();
  timer = window.setInterval(refresh, 3000);
  clock = window.setInterval(() => (now.value = Date.now()), 1000);
  window.addEventListener("hashchange", hashChanged);
});
onUnmounted(() => {
  window.clearInterval(timer);
  window.clearInterval(clock);
  window.clearTimeout(toastTimer);
  refreshQueued = false;
  pending?.abort();
  window.removeEventListener("hashchange", hashChanged);
});
const paths = computed(() =>
  [...(dashboard.value?.paths || [])].sort(
    (a, b) =>
      Number(b.online) - Number(a.online) ||
      Number(b.available) - Number(a.available),
  ),
);
const clients = computed(() =>
  (dashboard.value?.stats.connections || []).map((c) => ({
    ...c,
    name: c.path,
    action: { read: "拉流", publish: "输入", forward: "转推" }[c.state],
    entryLabel: c.jt1078
      ? c.jt1078.transport.toUpperCase()
      : c.type.endsWith("Source") && c.type !== "gb28181Source"
        ? "静态源"
        : entryName(c.entry),
  })),
);
const sourcePeers = computed(
  () => new Map(publishers.value.map((c) => [c.name, c.remoteAddr])),
);
const publishers = computed(() =>
  clients.value.filter((c) => c.state === "publish"),
);
async function kick(c: Connection) {
  if (
    !confirm(
      "确定断开 " +
        protocol(c.type) +
        " 连接 " +
        c.remoteAddr +
        "（" +
        c.path +
        "）？",
    )
  )
    return;
  try {
    const res = await fetch(
      "/kick?" + new URLSearchParams({ type: c.type, id: c.id }),
      { method: "POST", headers: { "X-MediaMTX-Kick": "1" } },
    );
    toast.value = res.ok
      ? "已请求断开连接"
      : res.status === 404
        ? "连接已结束"
        : "无法断开，请检查权限";
  } catch {
    toast.value = "请求失败，请检查网络";
  }
  window.clearTimeout(toastTimer);
  toastTimer = window.setTimeout(() => (toast.value = ""), 2400);
}
const matches = (s: string) =>
  s.toLowerCase().includes(search.value.trim().toLowerCase());
const connections = computed(() =>
  clients.value.filter(
    (c) =>
      (filter.value === "全部" || c.action === filter.value) &&
      matches(
        [
          c.name,
          c.id,
          protocol(c.type),
          c.remoteAddr,
          c.gb28181?.ssrc,
          c.jt1078 && jtRoute(c.jt1078),
          c.jt1078?.localAddr,
          c.entryLabel,
        ].join(" "),
      ),
  ),
);
const connectionCounts = computed(() => {
  const counts = { publish: 0, read: 0, forward: 0 };
  for (const c of connections.value) counts[c.state]++;
  return counts;
});
function state(stream: Stream) {
  return stream.online ? "在线" : stream.available ? "待机" : "离线";
}
const filtered = computed(() =>
  paths.value.filter(
    (s) =>
      (matches(s.name) ||
        (s.source?.jt1078 &&
          matches(
            [
              jtRoute(s.source.jt1078),
              s.source.jt1078.localAddr,
              protocol(s.source.type),
            ].join(" "),
          ))) &&
      (filter.value === "全部" || state(s) === filter.value),
  ),
);
const previews = computed(() => {
  const list = filtered.value.filter((s) => s.available && !isPS(s));
  return list.sort(
    (a, b) => Number(b.name === chosen.value) - Number(a.name === chosen.value),
  );
});
const total = computed(() =>
  page.value.id === "connections"
    ? connections.value.length
    : page.value.id === "preview"
      ? previews.value.length
      : filtered.value.length,
);
watch([search, filter, tiles], () => (offset.value = 0));
watch(total, (n) => {
  if (offset.value >= n) offset.value = 0;
});
const shown = computed(() =>
  home.value
    ? paths.value.filter((p) => p.available).slice(0, 5)
    : filtered.value.slice(offset.value, offset.value + size.value),
);
const endpoints = computed(() => dashboard.value?.endpoints || {});
const psLinks = computed(() => {
  const path = paths.value.find((s) => s.name === linkName.value);
  return path && isPS(path);
});
const playbackEndpoints = computed(() =>
  psLinks.value
    ? Object.fromEntries(
        Object.entries(endpoints.value).filter(
          ([key]) => key === "RTSP" || key === "RTSPS",
        ),
      )
    : endpoints.value,
);
const stats = [
  { label: "在线直播流", icon: Radio, key: "online", color: "blue" },
  { label: "拉流连接", icon: Users, key: "readers", color: "green" },
  { label: "入站带宽", icon: ArrowDownLeft, key: "in", color: "blue" },
  { label: "出站带宽", icon: ArrowUpRight, key: "out", color: "purple" },
] as const;
function spark(key: keyof Point) {
  const vals = dashboard.value?.history.slice(-20).map((p) => p[key]) || [];
  const max = Math.max(...vals, 1);
  return vals
    .map(
      (v, i) =>
        (i ? "L" : "M") +
        " " +
        (i * 88) / Math.max(1, vals.length - 1) +
        " " +
        (31 - (27 * v) / max),
    )
    .join(" ");
}
function openPreview(name: string) {
  chosen.value = name;
  tiles.value = 1;
  location.hash = "preview";
}
const publish = computed(() =>
  ["RTMP", "RTMPS", "RTSP", "RTSPS"].find((p) => endpoints.value[p]),
);
const pushCommand = computed(() => {
  const scheme = publish.value;
  if (!scheme) return "";
  const format = scheme.startsWith("RTMP") ? "flv" : "rtsp -rtsp_transport tcp";
  return (
    "ffmpeg -re -stream_loop -1 -i input.mp4 -c:v libx264 -tune zerolatency -g 50 -c:a aac -f " +
    format +
    " " +
    address(endpoints.value, scheme, "live/cam")
  );
});
async function links(name = "") {
  linkName.value = name;
  await nextTick();
  dialog.value?.showModal();
}
async function copy(value: string) {
  try {
    if (navigator.clipboard) await navigator.clipboard.writeText(value);
    else {
      const el = document.createElement("textarea");
      el.value = value;
      (dialog.value?.open ? dialog.value : document.body).appendChild(el);
      el.select();
      const success = document.execCommand("copy");
      el.remove();
      if (!success) throw new Error();
    }
    toast.value = "已复制到剪贴板";
  } catch {
    toast.value = "复制失败，请手动选择复制";
  }
  window.clearTimeout(toastTimer);
  toastTimer = window.setTimeout(() => (toast.value = ""), 1900);
}
</script>

<template>
  <div class="shell" :class="{ dark }">
    <aside>
      <a href="#overview" class="brand"
        ><img src="/mark.svg" alt="" />MediaMTX</a
      >
      <nav>
        <a
          v-for="item in nav"
          :key="item.id"
          :href="'#' + item.id"
          :aria-current="page.id === item.id ? 'page' : undefined"
        >
          <component :is="item.icon" :size="19" />{{ item.label }}
        </a>
      </nav>
      <div class="sidefoot">
        <button class="help" @click="links()">
          <CircleHelp :size="18" />推流指南
        </button>
        <div class="machine">
          <div class="machine-icon"><Server :size="19" /></div>
          <div class="min-w-0">
            <b class="truncate block">{{ host }}</b
            ><small>MediaMTX {{ dashboard?.version }}</small>
          </div>
        </div>
      </div>
    </aside>
    <main>
      <div class="mast flex items-center justify-between">
        <h1>{{ page.title }}</h1>
        <div class="tools flex items-center">
          <span
            class="updated"
            v-if="last && !failure && page.id !== 'config' && !mediaPanel"
            >{{ time(last.time) }} 更新</span
          >
          <button
            class="icon"
            :disabled="busy"
            @click="
              page.id === 'config'
                ? configPanel?.reload()
                : mediaPanel
                  ? mediaPanel.load()
                  : refresh()
            "
            title="刷新数据"
            aria-label="刷新数据"
          >
            <RefreshCw :size="17" :class="{ spin: busy }" />
          </button>
          <button
            class="icon"
            @click="dark = !dark"
            :aria-label="dark ? '切换到浅色' : '切换到深色'"
            :title="dark ? '切换到浅色' : '切换到深色'"
          >
            <Sun v-if="dark" :size="18" /><Moon v-else :size="17" />
          </button>
          <button
            class="icon mobile-help"
            @click="links()"
            aria-label="推流指南"
          >
            <CircleHelp :size="18" />
          </button>
        </div>
      </div>
      <div v-if="failure" class="warning" role="alert">
        {{ failure }}<button @click="refresh">立即重试</button>
      </div>
      <div v-if="!dashboard && !failure" class="empty">
        <RefreshCw class="spin" />正在连接 MediaMTX…
      </div>
      <ConfigPanel
        v-if="dashboard && page.id === 'config'"
        ref="configPanel"
        :dark="dark"
      />
      <MediaPanel
        v-else-if="
          dashboard && (page.id === 'recordings' || page.id === 'senders')
        "
        ref="mediaPanel"
        :key="page.id"
        :senders="page.id === 'senders'"
        :admin="canKick"
        :control="control"
        :playback="playback"
      />
      <GBPanel
        v-else-if="dashboard && page.id === 'gb28181'"
        :status="dashboard"
        :admin="canManageGB"
        :diagnostics="control"
        @diagnose="diagnostics?.open($event)"
        :now="now"
        @refresh="refreshSessions"
        @links="links"
        @copy="copy"
        @preview="openPreview"
      />
      <template v-else-if="dashboard && last">
        <template v-if="home">
          <section class="metrics">
            <div
              v-for="metric in stats"
              :key="metric.key"
              class="metric panel"
              :class="metric.color"
            >
              <div class="stat-name">
                <span
                  ><component
                    :is="metric.icon"
                    :size="18"
                    :stroke-width="2.15" /></span
                >{{ metric.label }}
              </div>
              <div class="value">
                <template v-if="metric.key === 'in' || metric.key === 'out'"
                  >{{
                    dashboard.history.length > 1
                      ? (
                          last[metric.key] /
                          (last[metric.key] >= 1e9 ? 1e9 : 1e6)
                        ).toFixed(2)
                      : "—"
                  }}<small>{{
                    last[metric.key] >= 1e9 ? "Gbps" : "Mbps"
                  }}</small></template
                >
                <template v-else>{{ last[metric.key] }}</template>
              </div>
              <svg
                v-if="dashboard.history.length > 1"
                viewBox="0 0 88 36"
                aria-hidden="true"
              >
                <defs>
                  <linearGradient :id="metric.key" x1="0" y1="0" x2="0" y2="1">
                    <stop stop-color="currentColor" stop-opacity=".25" />
                    <stop
                      offset="1"
                      stop-color="currentColor"
                      stop-opacity="0"
                    />
                  </linearGradient>
                </defs>
                <path
                  :d="spark(metric.key) + ' L88 36 H0Z'"
                  :fill="'url(#' + metric.key + ')'"
                />
                <path
                  :d="spark(metric.key)"
                  fill="none"
                  stroke="currentColor"
                  stroke-width="2"
                  stroke-linejoin="round"
                  stroke-linecap="round"
                />
              </svg>
            </div>
          </section>
          <section class="overview">
            <Trend :history="dashboard.history" :dark="dark" />
            <article class="panel health">
              <img src="/server.svg" alt="" />
              <h2>服务状态</h2>
              <div class="health-label" :class="{ bad: failure }">
                <i></i>{{ failure ? "连接中断" : "运行正常" }}
              </div>
              <div class="uptime">
                <small>运行时间</small
                ><b>{{ duration(dashboard.started, now) }}</b>
              </div>
              <div class="system">
                <div title="MediaMTX 进程 CPU 用量，单核为 100%">
                  <Cpu />CPU 使用率<b>{{
                    dashboard.cpu == null ? "—" : dashboard.cpu.toFixed(1) + "%"
                  }}</b>
                </div>
                <div title="Go 堆对象占用的内存">
                  <HardDrive />堆内存<b>{{ traffic(dashboard.heap) }}</b>
                </div>
                <div>
                  <Activity />Goroutines<b>{{ dashboard.goroutines }}</b>
                </div>
              </div>
            </article>
          </section>
          <ProtocolSummary :data="dashboard" />
        </template>
        <div class="actions" v-else>
          <div class="segments" v-if="page.id === 'preview'">
            <button
              v-for="n in [1, 4, 9, 16]"
              :key="n"
              @click="tiles = n"
              :aria-pressed="tiles === n"
            >
              <Square v-if="n === 1" :size="15" /><Grid2x2
                v-else
                :size="15"
              />{{ n === 1 ? "单画面" : n + " 画面" }}
            </button>
          </div>
          <div v-else class="segments">
            <button
              v-for="option in page.id === 'connections'
                ? ['全部', '输入', '拉流', '转推']
                : ['全部', '在线', '待机', '离线']"
              :key="option"
              :aria-pressed="filter === option"
              @click="filter = option"
            >
              {{ option }}
            </button>
          </div>
          <label class="search"
            ><Search :size="16" /><input
              type="search"
              v-model="search"
              :placeholder="
                page.id === 'connections'
                  ? '搜索流名、协议、IP 或 ID'
                  : '搜索直播流'
              "
              aria-label="搜索"
          /></label>
        </div>

        <section v-if="home || page.id === 'streams'" class="panel table-panel">
          <header>
            <h2>
              {{ home ? "活跃直播流" : "流列表"
              }}<span>{{
                home ? paths.filter((s) => s.available).length : total
              }}</span>
            </h2>
            <a v-if="home" href="#streams"
              >查看全部 <ChevronRight :size="15"
            /></a>
            <button v-else class="text-btn" @click="links()">
              推流指南 <ChevronRight :size="15" />
            </button>
          </header>
          <div v-if="shown.length" class="scroll">
            <table>
              <thead>
                <tr>
                  <th>流名称</th>
                  <th>状态</th>
                  <th>来源</th>
                  <th>编码</th>
                  <th>拉流数</th>
                  <th>在线时长</th>
                  <th v-if="!home">帧率</th>
                  <th v-if="!home">入站 / 出站带宽</th>
                  <th v-if="!home">入站 / 出站流量</th>
                  <th>操作</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="s in shown" :key="s.name">
                  <td>
                    <div class="name">
                      <span><Video :size="17" /></span>
                      <div>
                        <b :title="s.name">{{ s.name }}</b
                        ><small v-if="!home"
                          >{{ resolution(s) }}
                          {{ s.recording ? "录制中" : "" }}</small
                        >
                      </div>
                    </div>
                  </td>
                  <td>
                    <span
                      class="state"
                      :class="{
                        live: s.online,
                        idle: !s.online && s.available,
                      }"
                      ><i></i>{{ state(s) }}</span
                    >
                  </td>
                  <td>
                    {{ s.source ? protocol(s.source.type) : "—" }}
                    <template v-if="!home"
                      ><small class="detail">{{
                        s.source?.gb28181?.remoteAddr ||
                        s.source?.jt1078?.remoteAddr ||
                        sourcePeers.get(s.name)
                      }}</small>
                      <small v-if="s.source?.gb28181" class="detail"
                        >{{ s.source.gb28181.transport }} · SSRC
                        {{ s.source.gb28181.ssrc ?? "自动" }}</small
                      >
                      <template v-if="s.source?.jt1078">
                        <small class="detail">{{
                          jtRoute(s.source.jt1078)
                        }}</small>
                        <small class="detail"
                          >{{ s.source.jt1078.transport.toUpperCase() }} ·
                          {{ s.source.jt1078.localAddr }}</small
                        >
                      </template>
                      <small
                        v-if="
                          s.source?.jt1078?.waitingKeyFrame ||
                          s.source?.gb28181?.waitingKeyFrame
                        "
                        class="detail"
                        >等待视频关键帧</small
                      ></template
                    >
                  </td>
                  <td>{{ codecs(s) }}</td>
                  <td>{{ s.readerCount }}</td>
                  <td>{{ duration(s.onlineTime, now) }}</td>
                  <td v-if="!home">
                    {{
                      s.fps != null &&
                      (s.inboundVideoFrames > 0 || resolution(s))
                        ? s.fps.toFixed(1) + " fps"
                        : "—"
                    }}
                  </td>
                  <td v-if="!home">
                    {{ bitrate(s.inRate) }} / {{ bitrate(s.outRate) }}
                  </td>
                  <td v-if="!home">
                    {{ traffic(s.inboundBytes) }} /
                    {{ traffic(s.outboundBytes) }}
                  </td>
                  <td>
                    <div class="ops">
                      <button
                        :aria-label="'预览 ' + s.name"
                        :title="
                          isPS(s)
                            ? 'PS 透传需使用支持该格式的 RTSP 客户端'
                            : '预览'
                        "
                        :disabled="!s.available || isPS(s)"
                        @click="openPreview(s.name)"
                      >
                        <Play :size="16" fill="currentColor" />
                      </button>
                      <button
                        v-if="control"
                        :aria-label="'媒体诊断 ' + s.name"
                        title="媒体诊断"
                        @click="diagnostics?.open(s.name)"
                      >
                        <Activity :size="18" />
                      </button>
                      <button
                        :aria-label="'播放地址 ' + s.name"
                        title="播放地址"
                        @click="links(s.name)"
                      >
                        <Link2 :size="18" />
                      </button>
                    </div>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
          <div v-else class="empty">
            <Radio /><b>{{
              search || filter !== "全部"
                ? "没有匹配的直播流"
                : "暂无活跃直播流"
            }}</b>
            <button
              class="text-btn"
              v-if="!search && filter === '全部'"
              @click="links()"
            >
              查看推流指南 <ChevronRight :size="14" />
            </button>
          </div>
        </section>
        <template v-if="page.id === 'preview'">
          <div
            class="players"
            v-if="previews.length"
            :class="{
              single: tiles === 1,
              nine: tiles === 9,
              sixteen: tiles === 16,
            }"
          >
            <Player
              v-for="s in previews.slice(offset, offset + tiles)"
              :key="s.name"
              :stream="s"
              :snapshots="control"
              :endpoints="endpoints"
              @links="links(s.name)"
            />
          </div>
          <div class="panel empty" v-else>
            <Monitor /><b>{{
              search ? "没有匹配的直播流" : "暂无可预览的直播流"
            }}</b
            ><button class="text-btn" @click="links()">推流指南</button>
          </div>
        </template>
        <section
          v-if="page.id === 'connections'"
          class="panel table-panel sessions"
        >
          <header>
            <h2>
              当前连接<span>{{ total }}</span>
            </h2>
            <small>
              输入 {{ connectionCounts.publish }} · 拉流
              {{ connectionCounts.read }} · 转推 {{ connectionCounts.forward }}
            </small>
          </header>
          <div class="scroll" v-if="connections.length">
            <table>
              <thead>
                <tr>
                  <th>流名称</th>
                  <th>方向</th>
                  <th>协议</th>
                  <th>对端 / 时长</th>
                  <th>实时带宽 / 流量</th>
                  <th>质量</th>
                  <th>连接 ID</th>
                  <th>操作</th>
                </tr>
              </thead>
              <tbody>
                <tr
                  v-for="c in connections.slice(offset, offset + size)"
                  :key="c.type + '/' + c.id"
                >
                  <td>
                    <div class="name">
                      <span><Network :size="17" /></span><b>{{ c.name }}</b>
                    </div>
                  </td>
                  <td>
                    <span
                      class="state"
                      :class="c.state === 'publish' ? 'incoming' : 'outgoing'"
                      >{{ c.action }}</span
                    >
                  </td>
                  <td>
                    {{ protocol(c.type) }} {{ c.entryLabel
                    }}<small class="detail"
                      >{{ c.codecs?.map(codecName).join(" · ") }}
                      {{ c.hevcMode }}</small
                    >
                  </td>
                  <td>
                    {{ c.remoteAddr || "—"
                    }}<small class="detail">{{
                      duration(c.created, now)
                    }}</small>
                  </td>
                  <td>
                    {{ bitrate(c.state === "publish" ? c.inRate : c.outRate)
                    }}<small class="detail">{{
                      traffic(
                        c.state === "publish"
                          ? c.inboundBytes
                          : c.outboundBytes,
                      )
                    }}</small>
                  </td>
                  <td v-if="c.gb28181">
                    SSRC {{ c.gb28181.ssrc }} · {{ c.gb28181.transport }}
                    <small class="detail"
                      >收包 {{ c.gb28181.inboundRTPPackets }} · 丢失
                      {{ c.gb28181.inboundRTPPacketsLost }} ({{
                        loss(c.gb28181)
                      }})</small
                    >
                    <small
                      class="detail"
                      v-if="
                        c.gb28181.waitingKeyFrame ||
                        c.gb28181.skippedVideoFrames
                      "
                    >
                      {{ videoRecovery(c.gb28181) }}
                    </small>
                    <small class="detail" v-if="c.gb28181.transport === 'udp'"
                      >乱序恢复 {{ c.gb28181.inboundRTPPacketsReordered }} ·
                      迟到或重复 {{ c.gb28181.inboundRTPPacketsLate }}</small
                    >
                    <small
                      class="detail"
                      v-else-if="c.gb28181.inboundRTPPacketsLate"
                    >
                      重复 RTP 包 {{ c.gb28181.inboundRTPPacketsLate }}
                    </small>
                    <small class="detail"
                      >RTP 错误 {{ c.gb28181.inboundRTPPacketsInError }} ·
                      解复用错误 {{ c.gb28181.decodeErrors }} · 队列丢包
                      {{ c.gb28181.queueDrops }}</small
                    >
                  </td>
                  <td v-else-if="c.jt1078">
                    {{ jtRoute(c.jt1078) }}
                    <small class="detail"
                      >收包 {{ c.jt1078.inboundPackets }} · 发包
                      {{ c.jt1078.outboundPackets }}</small
                    >
                    <small
                      class="detail"
                      v-if="
                        c.jt1078.waitingKeyFrame || c.jt1078.skippedVideoFrames
                      "
                    >
                      {{ videoRecovery(c.jt1078) }}
                    </small>
                    <small class="detail" v-if="c.jt1078.transport === 'udp'"
                      >序号缺失 {{ c.jt1078.missingPackets }} · 乱序恢复
                      {{ c.jt1078.reorderedPackets }} · 迟到或重复
                      {{ c.jt1078.latePackets }}</small
                    >
                    <small
                      class="detail"
                      v-else-if="
                        c.jt1078.missingPackets || c.jt1078.latePackets
                      "
                    >
                      序号缺失 {{ c.jt1078.missingPackets }} · 重复
                      {{ c.jt1078.latePackets }}
                    </small>
                    <small class="detail"
                      >解码错误 {{ c.jt1078.decodeErrors }} · 队列丢包
                      {{ c.jt1078.queueDrops }}</small
                    >
                  </td>
                  <td v-else>
                    {{
                      c.state !== "publish" &&
                      [
                        "httpFlvConn",
                        "httpFmp4Conn",
                        "rtmpConn",
                        "rtmpsConn",
                        "srtConn",
                        "webRTCSession",
                        "srt",
                        "webRTC",
                        "gb28181Sender",
                      ].includes(c.type)
                        ? "丢帧 " + c.outboundFramesDiscarded
                        : "—"
                    }}
                  </td>
                  <td>
                    <code :title="c.id">{{
                      c.id.length > 8 ? c.id.slice(0, 8) + "…" : c.id
                    }}</code>
                  </td>
                  <td>
                    <div class="ops">
                      <button
                        v-if="canKick && c.kickable"
                        title="断开连接"
                        aria-label="断开连接"
                        @click="kick(c)"
                      >
                        <X :size="16" />
                      </button>
                      <button
                        title="复制 ID"
                        aria-label="复制 ID"
                        @click="copy(c.id)"
                      >
                        <Copy :size="16" />
                      </button>
                    </div>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
          <div class="empty" v-else>
            <Network /><b
              >暂无{{ search || filter !== "全部" ? "匹配的" : "" }}连接</b
            >
          </div>
        </section>
        <div class="pager" v-if="!home && total > size">
          <button
            class="icon"
            aria-label="上一页"
            :disabled="!offset"
            @click="offset -= size"
          >
            <ChevronLeft :size="18" />
          </button>
          {{ offset + 1 }} – {{ Math.min(offset + size, total) }} / {{ total }}
          <button
            class="icon"
            aria-label="下一页"
            :disabled="offset + size >= total"
            @click="offset += size"
          >
            <ChevronRight :size="18" />
          </button>
        </div>
      </template>
    </main>
    <PathDiagnostics v-if="dashboard && control" ref="diagnostics" />
    <dialog
      ref="dialog"
      @click.self="dialog?.close()"
      aria-labelledby="modal-title"
    >
      <div class="sheet">
        <header>
          <h2 id="modal-title">{{ linkName ? "播放地址" : "推流指南" }}</h2>
          <button class="icon" aria-label="关闭" @click="dialog?.close()">
            <X :size="18" />
          </button>
        </header>
        <template v-if="linkName">
          <p>{{ linkName }}</p>
          <p v-if="psLinks">
            原始 PS/RTP 透传。客户端需支持 PS/90000
            和内部编码，加密内容由接收端处理。
          </p>
          <label v-for="(_, key) in playbackEndpoints" :key="key"
            >{{ key }}
            <div class="copy">
              <input
                readonly
                :value="address(endpoints, key, linkName)"
                @focus="($event.target as HTMLInputElement).select()"
              /><button
                :aria-label="'复制 ' + key"
                @click="copy(address(endpoints, key, linkName))"
              >
                <Copy :size="16" />
              </button>
            </div>
          </label>
          <p v-if="!Object.keys(playbackEndpoints).length">
            没有可用的播放地址。
          </p>
        </template>
        <template v-else-if="publish">
          <p>
            使用 FFmpeg 把本地视频推送到
            live/cam，替换命令中的文件名即可。请确保账号有推流权限。
          </p>
          <pre>{{ pushCommand }}</pre>
          <button class="primary" @click="copy(pushCommand)">
            <Copy :size="16" />复制命令
          </button>
        </template>
        <p v-else>请在服务配置中开启 RTMP 或 RTSP 后使用推流指南。</p>
        <div class="toast" v-if="toast" role="status">{{ toast }}</div>
      </div>
    </dialog>
    <div class="toast" v-if="toast && !dialog?.open" role="status">
      {{ toast }}
    </div>
  </div>
</template>
