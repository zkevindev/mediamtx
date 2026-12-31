<script setup lang="ts">
import { computed, ref, watch, onUnmounted } from "vue";
import { traffic } from "./data";
const props = defineProps<{
  senders: boolean;
  admin: boolean;
  control: boolean;
  playback: boolean;
}>();
type Segment = { start: string; duration: number | null };
type Recording = { name: string; segments: Segment[] };
type Sender = {
  stream: string;
  id: string;
  transport: string;
  state: string;
  ssrc: string;
  remoteAddr: string;
  localAddr: string;
  outboundBytes: number;
  outboundFramesDiscarded: number;
  rtcpMux?: boolean;
  rtcpSenderReports?: number;
  rtcpReceiverReports?: number;
  rtcpFractionLost?: number;
  rtcpJitterMs?: number;
  rtcpRoundTripMs?: number;
};
const records = ref<Recording[]>([]),
  sessions = ref<Sender[]>([]);
const page = ref(0),
  pages = ref(0),
  path = ref(""),
  date = ref(""),
  failure = ref(""),
  loading = ref(false);
const selected = ref<Segment>(),
  from = ref(0),
  length = ref(0);
let pending: AbortController | undefined;
function localDay(value: string) {
  const d = new Date(value);
  return new Date(d.getTime() - d.getTimezoneOffset() * 60000)
    .toISOString()
    .slice(0, 10);
}
const segments = computed(
  () =>
    records.value
      .find((r) => r.name === path.value)
      ?.segments.filter(
        (s) => !date.value || localDay(s.start) === date.value,
      ) ?? [],
);
function select(s?: Segment) {
  selected.value = s;
  from.value = 0;
  length.value = s?.duration ?? 0;
}
watch([path, date], () => select());
const url = computed(() => {
  const s = selected.value;
  if (
    !s?.duration ||
    !props.playback ||
    !(
      from.value >= 0 &&
      length.value > 0 &&
      from.value + length.value <= s.duration + 0.0001
    )
  )
    return "";
  const start = from.value
    ? new Date(Date.parse(s.start) + 1000 * from.value).toISOString()
    : s.start;
  return (
    "/playback/get?" +
    new URLSearchParams({
      path: path.value,
      start,
      duration: String(length.value),
    })
  );
});
async function load() {
  pending?.abort();
  if (!props.control) {
    loading.value = false;
    return;
  }
  const op = new AbortController();
  pending = op;
  loading.value = true;
  failure.value = "";
  try {
    const res = await fetch(
      "/v3/" +
        (props.senders ? "gb28181/send" : "recordings") +
        "/list?page=" +
        page.value +
        "&itemsPerPage=50",
      { signal: op.signal },
    );
    if (!res.ok) throw Error(String(res.status));
    const data = await res.json();
    if (op.signal.aborted) return;
    pages.value = data.pageCount;
    if (page.value > 0 && page.value >= pages.value) {
      page.value--;
      return;
    }
    if (props.senders) sessions.value = data.items ?? [];
    else {
      records.value = data.items ?? [];
      if (!records.value.some((r) => r.name === path.value))
        path.value = records.value[0]?.name ?? "";
      if (
        selected.value &&
        !segments.value.some((s) => s.start === selected.value?.start)
      )
        select();
    }
  } catch {
    if (!op.signal.aborted)
      failure.value = "读取失败，请检查接口权限和服务状态";
  } finally {
    if (!op.signal.aborted) loading.value = false;
  }
}
defineExpose({ load });
watch([page, () => props.control], load, {
  immediate: true,
});
onUnmounted(() => pending?.abort());
async function remove(s: Sender | Segment) {
  const sender = "id" in s;
  if (
    !confirm(
      sender
        ? "停止向 " + (s.remoteAddr || s.localAddr) + " 发送 " + s.stream + "？"
        : "永久删除 " + path.value + " 于 " + s.start + " 开始的录像分片？",
    )
  )
    return;
  try {
    const res = await fetch(
      sender
        ? "/v3/gb28181/send/close"
        : "/v3/recordings/segments/delete?" +
            new URLSearchParams({ path: path.value, start: s.start }),
      {
        method: sender ? "POST" : "DELETE",
        headers: {
          "X-MediaMTX-Manage": "1",
          "Content-Type": "application/json",
        },
        body: sender ? JSON.stringify({ id: s.id }) : undefined,
      },
    );
    if (!res.ok) throw Error(String(res.status));
    await load();
  } catch {
    failure.value = "操作失败，请刷新列表并检查管理员权限";
  }
}
</script>
<template>
  <section class="panel library">
    <div class="flex flex-wrap items-center gap-3">
      <strong>{{ senders ? "发送会话" : "本地录像" }}</strong>
      <template v-if="control">
        <select
          v-if="!senders && records.length"
          v-model="path"
          aria-label="录像路径"
        >
          <option v-for="r in records" :key="r.name">{{ r.name }}</option>
        </select>
        <input
          v-if="!senders"
          type="date"
          v-model="date"
          aria-label="分片开始日期"
        />
        <span v-if="loading" role="status">正在读取…</span>
        <div v-if="pages > 1" class="flex gap-3">
          <button :disabled="!page" @click="page--">上一页</button
          >{{ page + 1 }} / {{ pages
          }}<button :disabled="page + 1 >= pages" @click="page++">
            下一页
          </button>
        </div>
      </template>
    </div>
    <div v-if="!control" class="empty">请先在配置中启用 Control API</div>
    <div v-else-if="failure" class="warning" role="alert">
      {{ failure
      }}<button
        @click="
          select();
          load();
        "
      >
        重新加载
      </button>
    </div>
    <template v-else-if="senders">
      <div v-if="!sessions.length && !loading" class="empty">
        暂无级联发送会话
      </div>
      <div v-for="s in sessions" :key="s.id" class="row">
        <div class="grow">
          <strong>{{ s.stream }}</strong
          ><small
            >{{ s.transport }} · {{ s.localAddr }} →
            {{ s.remoteAddr || "等待连接" }}</small
          >
          <small v-if="s.rtcpMux || s.rtcpReceiverReports">
            RTCP · 已发 SR {{ s.rtcpSenderReports ?? 0 }} · 收到 RR
            {{ s.rtcpReceiverReports ?? 0 }}
            <template v-if="s.rtcpFractionLost != null">
              · 对端丢包 {{ (s.rtcpFractionLost * 100).toFixed(2) }}%</template
            >
            <template v-if="s.rtcpJitterMs != null">
              · 抖动 {{ s.rtcpJitterMs.toFixed(1) }} ms</template
            >
            <template v-if="s.rtcpRoundTripMs != null">
              · RTT {{ s.rtcpRoundTripMs.toFixed(2) }} ms</template
            >
          </small>
        </div>
        <span>SSRC {{ s.ssrc }}</span
        ><span>{{
          s.state === "streaming"
            ? "发送中"
            : s.state === "waiting"
              ? "等待连接"
              : "异常"
        }}</span>
        <span
          >已发 {{ traffic(s.outboundBytes) }} · 丢弃
          {{ s.outboundFramesDiscarded }} 帧</span
        >
        <button v-if="admin" class="text-btn" @click="remove(s)">
          停止发送
        </button>
      </div>
    </template>
    <template v-else>
      <p v-if="!playback" class="mt-4">
        启用 playback 后可在线播放和下载 fMP4 录像。
      </p>
      <div v-if="!segments.length && !loading" class="empty">
        没有符合条件的录像分片
      </div>
      <div v-if="selected?.duration && playback" class="mt-4">
        <video
          v-if="url"
          controls
          autoplay
          muted
          playsinline
          :src="url"
          @error="
            failure = '回放失败，请检查 playback 权限、分片和浏览器编码支持'
          "
        />
        <div class="flex flex-wrap items-center gap-3 mt-3">
          <label
            >起点（秒）
            <input
              v-model.number="from"
              type="number"
              min="0"
              :max="selected.duration"
              step="0.1"
              @change="length = Math.max(0, selected.duration - from)"
          /></label>
          <label
            >时长（秒）
            <input
              v-model.number="length"
              type="number"
              min="0"
              :max="selected.duration - from"
              step="0.1"
          /></label>
          <a
            v-if="url"
            class="text-btn"
            :href="url + '&format=mp4'"
            download="recording.mp4"
            >下载选段</a
          ><span v-else>选段超出分片范围</span>
        </div>
      </div>
      <div v-for="s in segments" :key="s.start" class="row">
        <span class="grow">{{ new Date(s.start).toLocaleString() }}</span>
        <span>{{
          s.duration ? s.duration.toFixed(2) + " 秒" : "时长未知"
        }}</span>
        <button
          v-if="playback && s.duration"
          class="text-btn"
          @click="select(s)"
        >
          回放 / 下载
        </button>
        <button v-if="admin" class="text-btn" @click="remove(s)">
          删除分片
        </button>
      </div>
    </template>
  </section>
</template>
<style scoped>
.library {
  padding: var(--gap);
  overflow-wrap: anywhere;
}
.row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 16px;
  border-top: 1px solid var(--line);
  padding: 16px 0;
  margin-top: 10px;
}
small {
  display: block;
  color: var(--muted);
}
video {
  display: block;
  position: static;
  height: auto;
  background: #101622;
  max-height: 48vh;
  aspect-ratio: 16/9;
  border-radius: 14px;
}
input,
select {
  padding: 7px 12px;
  max-width: 100%;
  border: 1px solid var(--line);
  background: var(--inset);
  border-radius: 9px;
}
input[type="number"] {
  width: 110px;
}
</style>
