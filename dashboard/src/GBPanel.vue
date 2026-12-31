<script setup lang="ts">
import { computed, ref, watch } from "vue";
import {
  Activity,
  Cctv,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  Copy,
  Link2,
  Play,
  Plus,
  Search,
  Square,
} from "@lucide/vue";
import { duration, loss, traffic, type GBSession, type Status } from "./data";
import { receivers, changeReceiver, sdp } from "./gb28181";
import GBForm from "./GBForm.vue";

const props = defineProps<{
  status: Status;
  admin: boolean;
  diagnostics: boolean;
  now: number;
}>();
const emit = defineEmits<{
  refresh: [];
  diagnose: [name: string];
  links: [name: string];
  preview: [name: string];
  copy: [value: string];
}>();
const query = ref("");
const filter = ref("全部");
const expanded = ref("");
const creating = ref(false);
const closing = ref("");
const error = ref("");
const offset = ref(0);
let focusSession = "";
const size = 10;
const rows = computed(() => receivers(props.status));
const filtered = computed(() =>
  rows.value.filter(
    (r) =>
      (filter.value === "全部" ||
        (filter.value === "动态" ? r.session : !r.session)) &&
      [r.name, r.ssrc, r.local, r.remote]
        .join(" ")
        .toLowerCase()
        .includes(query.value.trim().toLowerCase()),
  ),
);
const visible = computed(() =>
  filtered.value.slice(offset.value, offset.value + size),
);
watch([query, filter], () => (offset.value = 0));
watch(filtered, (list) => {
  if (offset.value >= list.length) offset.value = 0;
});
function opened(session: GBSession) {
  creating.value = false;
  query.value = "";
  filter.value = "全部";
  focusSession = session.id;
  emit("refresh");
}
watch(rows, (list) => {
  if (!focusSession) return;
  const index = list.findIndex((r) => r.key === focusSession);
  if (index < 0) return;
  offset.value = Math.floor(index / size) * size;
  expanded.value = focusSession;
  focusSession = "";
});
async function closeSession(session: GBSession) {
  if (
    closing.value ||
    !confirm(
      "关闭「" +
        session.stream +
        "」的国标收流？该路播放会中断，其他共享端口的会话不受影响。",
    )
  )
    return;
  error.value = "";
  closing.value = session.id;
  try {
    await changeReceiver("close", { stream: session.stream, id: session.id });
    expanded.value = "";
  } catch (e) {
    error.value =
      e instanceof TypeError
        ? "请求失败，请刷新列表确认会话状态。"
        : (e as Error).message;
  } finally {
    closing.value = "";
    emit("refresh");
  }
}
</script>

<template>
  <section class="panel gb">
    <header>
      <div>
        <h2>
          收流会话<span>{{ rows.length }}</span>
        </h2>
        <p v-if="status.gb28181">
          {{ rows.filter((r) => r.online).length }} 路收流中 ·
          {{ status.gb28181.length }} 路动态 ·
          {{ rows.length - status.gb28181.length }} 路静态
        </p>
      </div>
      <button
        v-if="admin"
        class="primary"
        @click="
          error = '';
          creating = true;
        "
      >
        <Plus :size="17" />新建收流
      </button>
      <small v-else>只读模式</small>
    </header>
    <div class="toolbar">
      <div class="segments" aria-label="会话类型" role="group">
        <button
          v-for="name in ['全部', '动态', '静态']"
          :key="name"
          :aria-pressed="filter === name"
          @click="filter = name"
        >
          {{ name }}
        </button>
      </div>
      <label class="search"
        ><Search :size="16" /><input
          type="search"
          v-model="query"
          aria-label="搜索国标会话"
          placeholder="搜索流名、IP、端口或 SSRC"
      /></label>
    </div>
    <div v-if="!admin" class="note">
      仅已登录且具有 api 和 dashboardConfig 权限的管理员可开启或关闭动态收流。
    </div>
    <div class="warning" role="alert" v-if="error">
      {{ error }}<button @click="error = ''">知道了</button>
    </div>
    <div v-if="!status.gb28181" class="empty">
      会话状态更新中，正在重新获取列表…
    </div>
    <div v-else-if="!visible.length" class="empty">
      <Cctv />
      <b>{{ rows.length ? "没有匹配的会话" : "暂无国标收流会话" }}</b>
      <p v-if="!rows.length">
        {{
          admin
            ? "新建动态会话，获取收流端口和 SSRC 后交给 SIP 平台点播。"
            : "设备接入后，可在这里查看收流状态和 RTP 统计。"
        }}
      </p>
    </div>
    <template v-else>
      <div class="line headings" aria-hidden="true">
        <span>流名称 / 类型</span><span>状态</span><span>本地地址 / 传输</span
        ><span>SSRC</span><span>收包 / 丢包率</span><span>操作</span>
      </div>
      <article v-for="r in visible" :key="r.key">
        <div class="line">
          <button
            class="title"
            :aria-expanded="expanded === r.key"
            @click="expanded = expanded === r.key ? '' : r.key"
          >
            <ChevronDown :size="16" />
            <span
              ><b :title="r.name">{{ r.name }}</b
              ><small
                >{{ r.session ? "动态" : "静态配置" }} ·
                {{ r.passthrough ? "PS 透传" : "详情" }}</small
              ></span
            >
          </button>
          <span
            class="state"
            :class="{
              live: r.online && !r.waiting,
              idle: r.waiting || (!r.online && r.local),
            }"
            ><i />{{ r.state }}</span
          >
          <div class="local">
            <button
              v-if="r.port"
              class="value-copy"
              title="复制端口"
              :aria-label="'复制端口 ' + r.port"
              @click="emit('copy', String(r.port))"
            >
              <span>{{ r.local }}</span
              ><Copy :size="13" />
            </button>
            <span v-else>—</span>
            <small>{{ r.transport }}{{ r.shared ? " · 复用" : "" }}</small>
          </div>
          <div>
            <small class="mobile">SSRC</small>
            <button
              v-if="r.ssrc"
              class="value-copy"
              title="复制 SSRC"
              :aria-label="'复制 SSRC ' + r.ssrc"
              @click="emit('copy', r.ssrc)"
            >
              <code>{{ r.ssrc }}</code
              ><Copy :size="13" />
            </button>
            <span v-else>自动识别</span>
            <small v-if="r.payloadType">PT {{ r.payloadType }}</small>
          </div>
          <div class="counts">
            <span
              ><span class="mobile">收包 </span
              >{{ r.stats?.inboundRTPPackets ?? "—" }}</span
            >
            <small>丢包率 {{ r.stats ? loss(r.stats) : "—" }}</small>
          </div>
          <div class="ops">
            <button
              :title="
                r.passthrough ? 'PS 透传需使用支持该格式的 RTSP 客户端' : '预览'
              "
              aria-label="预览"
              :disabled="!r.path?.available || r.passthrough"
              @click="emit('preview', r.name)"
            >
              <Play :size="16" />
            </button>
            <button
              v-if="diagnostics"
              title="媒体诊断"
              :aria-label="'媒体诊断 ' + r.name"
              @click="emit('diagnose', r.name)"
            >
              <Activity :size="17" />
            </button>
            <button
              title="播放地址"
              aria-label="播放地址"
              @click="emit('links', r.name)"
            >
              <Link2 :size="17" />
            </button>
            <button
              v-if="admin && r.session"
              class="stop"
              title="关闭收流"
              aria-label="关闭收流"
              :disabled="!!closing"
              @click="closeSession(r.session)"
            >
              <Square :size="15" />
            </button>
          </div>
        </div>
        <div class="details" v-if="expanded === r.key">
          <div>
            <h3>{{ r.name }}</h3>
            <dl>
              <template v-if="r.session">
                <dt>会话 ID</dt>
                <dd>
                  <button
                    class="value-copy"
                    title="复制会话 ID"
                    @click="emit('copy', r.session.id)"
                  >
                    <span>{{ r.session.id }}</span
                    ><Copy :size="13" />
                  </button>
                </dd>
                <dt>创建时长</dt>
                <dd>{{ duration(r.session.created, now) }}</dd>
                <dt>空闲超时</dt>
                <dd>
                  {{ r.session.timeout ? r.session.timeout + " 秒" : "不回收" }}
                </dd>
              </template>
              <dt>对端地址</dt>
              <dd>{{ r.remote || "—" }}</dd>
              <template v-if="r.stats">
                <dt>接收流量</dt>
                <dd>{{ traffic(r.stats.inboundBytes) }}</dd>
                <dt>RTP 丢包 / 错误</dt>
                <dd>
                  {{ r.stats.inboundRTPPacketsLost }} /
                  {{ r.stats.inboundRTPPacketsInError }}
                </dd>
                <template v-if="r.passthrough">
                  <dt>队列丢包</dt>
                  <dd>{{ r.stats.queueDrops }}</dd>
                </template>
                <template v-else>
                  <dt>等待关键帧 / 跳过视频帧</dt>
                  <dd>
                    {{ r.waiting ? "是" : "否" }} /
                    {{ r.stats.skippedVideoFrames }}
                  </dd>
                  <dt>解复用错误 / 队列丢包</dt>
                  <dd>{{ r.stats.decodeErrors }} / {{ r.stats.queueDrops }}</dd>
                </template>
                <template v-if="r.stats.transport === 'udp'">
                  <dt>乱序恢复 / 迟到或重复</dt>
                  <dd>
                    {{ r.stats.inboundRTPPacketsReordered }} /
                    {{ r.stats.inboundRTPPacketsLate }}
                  </dd>
                </template>
                <template v-else-if="r.stats.inboundRTPPacketsLate">
                  <dt>重复 RTP 包</dt>
                  <dd>{{ r.stats.inboundRTPPacketsLate }}</dd>
                </template>
                <template v-if="r.stats.listener">
                  <dt>共享路数 / 未知 SSRC</dt>
                  <dd>
                    {{ r.stats.listener.routes }} /
                    {{ r.stats.listener.unknownSSRC }}
                  </dd>
                </template>
              </template>
            </dl>
          </div>
          <div v-if="r.session">
            <div class="flex items-center justify-between">
              <h3>SDP 媒体参数示例</h3>
              <button class="text-btn" @click="emit('copy', sdp(r.session))">
                <Copy :size="14" />复制 SDP
              </button>
            </div>
            <pre>{{ sdp(r.session) }}</pre>
            <small v-if="r.session.listening"
              >请用设备可达的 IP，保留 SSRC 前导零，由 SIP 平台发起点播。</small
            >
            <small v-else
              >主动 TCP 已向设备发起连接。SDP 主动端使用占位端口
              9，本地连接端口不用于监听。</small
            >
          </div>
          <p v-else>静态收流由路径配置管理，不能在这里关闭。</p>
        </div>
      </article>
    </template>
    <div class="pager" v-if="filtered.length > size">
      <button
        class="icon"
        :disabled="!offset"
        aria-label="上一页"
        @click="offset -= size"
      >
        <ChevronLeft :size="17" />
      </button>
      {{ offset + 1 }} – {{ Math.min(offset + size, filtered.length) }} /
      {{ filtered.length }}
      <button
        class="icon"
        :disabled="offset + size >= filtered.length"
        aria-label="下一页"
        @click="offset += size"
      >
        <ChevronRight :size="17" />
      </button>
    </div>
    <GBForm
      v-if="admin && creating"
      @cancel="creating = false"
      @opened="opened"
    />
  </section>
</template>
<style scoped>
.gb {
  --pad: clamp(16px, 2vw, 26px);
  color: var(--text);
  font-size: 13px;
}
.gb > header,
.toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 20px var(--pad) 0;
}
h2,
h3,
.title b {
  color: var(--ink);
}
header p {
  color: var(--muted);
  margin-top: 5px;
}
.primary {
  font-size: 14px;
}
.toolbar {
  padding-block: 18px;
}
.search {
  background: var(--inset);
  box-shadow: none;
}
.search input {
  font-size: 13px;
  min-width: 0;
}
.note,
.warning {
  margin: 0 var(--pad) 15px;
  overflow-wrap: anywhere;
}
.note {
  color: var(--muted);
}
.empty {
  text-align: center;
  padding: 30px var(--pad) 60px;
  border-top: 1px solid var(--line);
}
.empty b {
  font-size: 16px;
  color: var(--ink);
}
.line {
  display: grid;
  grid-template-columns:
    minmax(130px, 1.4fr) 86px minmax(145px, 1.35fr)
    115px minmax(90px, 1fr) 110px;
  gap: 12px;
  align-items: center;
  padding: 16px var(--pad);
}
.headings {
  font-size: 12px;
  color: var(--muted);
  background: var(--inset);
  padding-block: 10px;
}
.headings span:last-child {
  text-align: right;
}
article + article,
.pager {
  border-top: 1px solid var(--line);
}
article:hover {
  background: color-mix(in srgb, var(--accent) 2%, transparent);
}
small {
  display: block;
}
.title {
  justify-content: start;
  text-align: left;
  min-width: 0;
  gap: 8px;
}
.title span {
  min-width: 0;
}
.title b {
  font-size: 14px;
  display: block;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.title svg {
  transform: rotate(-90deg);
  color: var(--muted);
}
.title[aria-expanded="true"] svg {
  transform: none;
  color: var(--accent);
}
.title:hover b,
.value-copy:hover {
  color: var(--accent);
}
.value-copy {
  max-width: 100%;
  text-align: left;
}
.value-copy span,
h3,
dd,
.counts {
  overflow-wrap: anywhere;
}
.value-copy svg {
  color: var(--muted);
}
.state {
  justify-self: start;
}
.ops {
  justify-self: end;
}
.ops .stop {
  color: light-dark(#c33934, #ff978d);
}
.ops .stop:hover:not(:disabled) {
  background: #e83f3312;
  color: light-dark(#ab241f, #ff978d);
}
.details {
  margin: 0 var(--pad) 18px;
  display: grid;
  grid-template-columns: minmax(0, 1.25fr) minmax(0, 1fr);
  gap: 24px;
  border-radius: 13px;
  padding: 18px;
  background: color-mix(in srgb, var(--inset) 72%, transparent);
}
h3 {
  font-size: 14px;
  font-weight: 600;
}
dl {
  display: grid;
  grid-template-columns: max-content minmax(0, 1fr);
  gap: 9px 16px;
  margin-top: 12px;
}
dt {
  color: var(--muted);
}
pre {
  background: var(--paper);
  margin: 10px 0;
  padding: 12px 14px;
  line-height: 1.55;
  font-size: 12px;
}
.pager {
  display: flex;
  padding-block: 14px;
}
.mobile {
  display: none;
}
@media (max-width: 950px), (min-width: 1051px) and (max-width: 1130px) {
  .headings {
    display: none;
  }
  article {
    border-top: 1px solid var(--line);
  }
  .line {
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 12px;
  }
  .state {
    justify-self: end;
  }
  .counts {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 3px 10px;
  }
  .mobile {
    display: inline;
  }
  small.mobile {
    display: block;
  }
  .details {
    grid-template-columns: minmax(0, 1fr);
    gap: 18px;
  }
}
@media (max-width: 680px) {
  .toolbar {
    flex-direction: column;
    align-items: stretch;
  }
  .segments button {
    flex: 1;
  }
  .gb > header {
    flex-wrap: wrap;
  }
  .primary {
    font-size: 13px;
    padding: 9px 12px;
  }
  .details {
    padding: 14px;
    margin-inline: 10px;
  }
  dl {
    font-size: 12px;
    gap: 7px 10px;
  }
  .ops {
    gap: 2px;
  }
}
</style>
