<script setup lang="ts">
import { onUnmounted, ref } from "vue";
import { Activity, RefreshCw, X } from "@lucide/vue";
import { bitrate } from "./data";
type Report = {
  status: string;
  issues: string[];
  sampleSeconds: number;
  source: string;
  transport?: string;
  codecs: string[];
  readers: number;
  bitrate: number;
  outboundBitrate: number;
  fps?: number;
  frameErrors: number;
  packets?: number;
  lost: number;
  packetLossRate?: number;
  reordered: number;
  late: number;
  queueDrops: number;
  decodeErrors: number;
  invalidPackets: number;
  timestampRepairs: number;
  jitterMs?: number;
  gopDuration?: number;
  audioVideoOffsetMs?: number;
};
const states: Record<string, string> = {
  healthy: "运行正常",
  degraded: "需要关注",
  offline: "未上线",
  sampling: "流已变化",
};
const issues: Record<string, string> = {
  sourceChanged: "采样期间媒体源发生变化，请重新检测",
  noPackets: "未收到匹配的媒体包，请核对收流端口和路由标识",
  packetsWithoutStream: "已收包但尚未上线，请检查封装、编码和关键帧",
  waitingKeyFrame: "正在等待关键帧",
  noInboundBytes: "本次采样无入站数据",
  noVideoFrames: "本次采样无视频帧",
  frameErrors: "有帧处理错误",
  packetLoss: "检测到丢包",
  queueDrops: "接收队列有丢弃",
  decodeErrors: "有媒体解包错误",
  invalidPackets: "收到无效报文",
  timestampRepaired: "已修正异常时间戳",
};
const dialog = ref<HTMLDialogElement>();
const name = ref("");
const data = ref<Report>();
const failed = ref(false);
let pending: AbortController | undefined;
function cancel() {
  pending?.abort();
  pending = undefined;
}
onUnmounted(cancel);
async function open(path: string) {
  cancel();
  name.value = path;
  data.value = undefined;
  failed.value = false;
  if (!dialog.value?.open) dialog.value?.showModal();
  const op = new AbortController();
  pending = op;
  try {
    const res = await fetch(
      "/v3/paths/diagnostics/" +
        path.split("/").map(encodeURIComponent).join("/"),
      { signal: op.signal, cache: "no-store" },
    );
    if (!res.ok) throw Error();
    const report = await res.json();
    if (!op.signal.aborted) data.value = report;
  } catch {
    if (!op.signal.aborted) failed.value = true;
  }
}
defineExpose({ open });
</script>
<template>
  <dialog
    ref="dialog"
    @close="cancel"
    @click.self="dialog?.close()"
    aria-labelledby="diag-title"
  >
    <div class="sheet">
      <header>
        <h2 id="diag-title"><Activity :size="20" />媒体诊断</h2>
        <button class="icon" aria-label="关闭" @click="dialog?.close()">
          <X :size="18" />
        </button>
      </header>
      <p>{{ name }}</p>
      <p v-if="failed" role="alert">
        读取失败，请检查路径是否存在及 API 权限。
      </p>
      <p v-else-if="!data" role="status">正在采样，请稍候…</p>
      <template v-else>
        <div class="summary">
          <strong :class="data.status">{{ states[data.status] }}</strong
          ><span>{{
            [data.transport?.toUpperCase() || data.source, ...data.codecs].join(
              " · ",
            )
          }}</span>
        </div>
        <ul v-if="data.issues.length">
          <li v-for="issue in data.issues" :key="issue">
            {{ issues[issue] || issue }}
          </li>
        </ul>
        <dl v-if="data.status !== 'sampling'">
          <div>
            <dt>入站码率</dt>
            <dd>{{ bitrate(data.bitrate) }}</dd>
          </div>
          <div>
            <dt>出站码率</dt>
            <dd>{{ bitrate(data.outboundBitrate) }}</dd>
          </div>
          <div v-if="data.fps != null">
            <dt>视频帧率</dt>
            <dd>{{ data.fps.toFixed(1) }} fps</dd>
          </div>
          <div>
            <dt>读取端</dt>
            <dd>{{ data.readers }}</dd>
          </div>
          <template v-if="data.packets != null">
            <div>
              <dt>收包 / 丢包</dt>
              <dd>{{ data.packets }} / {{ data.lost }}</dd>
            </div>
            <div>
              <dt>丢包率</dt>
              <dd>
                {{
                  data.packetLossRate == null
                    ? "—"
                    : (data.packetLossRate * 100).toFixed(2) + "%"
                }}
              </dd>
            </div>
            <div>
              <dt>乱序恢复 / 迟到</dt>
              <dd>{{ data.reordered }} / {{ data.late }}</dd>
            </div>
            <div>
              <dt>队列丢弃 / 解包错误</dt>
              <dd>{{ data.queueDrops }} / {{ data.decodeErrors }}</dd>
            </div>
            <div v-if="data.jitterMs != null">
              <dt>到达抖动</dt>
              <dd>{{ data.jitterMs.toFixed(2) }} ms</dd>
            </div>
            <div v-if="data.gopDuration != null">
              <dt>关键帧间隔</dt>
              <dd>{{ data.gopDuration.toFixed(2) }} s</dd>
            </div>
            <div v-if="data.audioVideoOffsetMs != null">
              <dt>音频 − 视频 PTS</dt>
              <dd>{{ data.audioVideoOffsetMs.toFixed(1) }} ms</dd>
            </div>
            <div v-if="data.timestampRepairs">
              <dt>时间戳修正</dt>
              <dd>{{ data.timestampRepairs }}</dd>
            </div>
          </template>
          <div>
            <dt>帧处理错误</dt>
            <dd>{{ data.frameErrors }}</dd>
          </div>
        </dl>
      </template>
      <footer>
        <span>{{
          data
            ? "采样时长 " + data.sampleSeconds.toFixed(2) + " 秒"
            : "仅采样，不启动拉流"
        }}</span
        ><button
          class="text-btn"
          :disabled="!data && !failed"
          @click="open(name)"
        >
          <RefreshCw :size="15" />重新检测
        </button>
      </footer>
    </div>
  </dialog>
</template>
<style scoped>
dialog {
  width: min(530px, 94vw);
}
h2,
button,
.summary,
footer {
  display: flex;
  align-items: center;
  gap: 8px;
}
h2 svg,
button {
  color: var(--accent);
}
.summary,
footer {
  justify-content: space-between;
  flex-wrap: wrap;
  margin-top: 18px;
  color: var(--text);
  font-size: 13px;
}
strong {
  border-radius: 7px;
  padding: 5px 10px;
  background: var(--inset);
}
.healthy {
  color: var(--success, #14976c);
  background: #17b77a16;
}
.degraded,
ul {
  color: #c48013;
}
ul {
  font-size: 14px;
  margin-top: 12px;
}
dl {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  margin-top: 12px;
  gap: 8px;
}
dl div {
  background: var(--inset);
  border-radius: 9px;
  padding: 10px 14px;
}
dt {
  font-size: 12px;
  color: var(--muted);
}
dd {
  font-variant-numeric: tabular-nums;
  font-size: 16px;
  font-weight: 600;
  margin-top: 2px;
}
</style>
