<script setup lang="ts">
import { computed, ref, onMounted } from "vue";
import { Cctv, X } from "@lucide/vue";
import { changeReceiver, transports } from "./gb28181";
import type { GBSession } from "./data";

const emit = defineEmits<{ opened: [session: GBSession]; cancel: [] }>();
const dialog = ref<HTMLDialogElement>();
const stream = ref("");
const transport = ref("udp");
const active = computed(() => transport.value === "tcp-active");
const ip = ref("127.0.0.1");
const port = ref(0);
const remote = ref("");
const ssrc = ref("");
const payloadType = ref(96);
const passthrough = ref(false);
const timeout = ref(120);
const multiplex = ref(true);
const busy = ref(false);
const error = ref("");
onMounted(() => dialog.value?.showModal());

async function submit() {
  if (busy.value) return;
  error.value = "";
  if (
    !/^[a-zA-Z0-9_./-]+$/.test(stream.value) ||
    ["all", "all_others"].includes(stream.value) ||
    stream.value
      .split("/")
      .some((part) => !part || part === "." || part === "..")
  ) {
    error.value = "请输入有效的流名，例如 gb/cam01。";
    return;
  }
  if (!active.value && !ip.value) {
    error.value = "请填写监听 IP。";
    return;
  }
  if (
    ssrc.value &&
    (!/^\d{1,10}$/.test(ssrc.value) ||
      Number(ssrc.value) < 1 ||
      Number(ssrc.value) > 4294967295)
  ) {
    error.value = "SSRC 应为 1 到 4294967295 之间的十进制数字，最多十位。";
    return;
  }
  busy.value = true;
  try {
    const res = await changeReceiver("open", {
      stream: stream.value,
      transport: transport.value,
      ssrc: ssrc.value,
      payloadType: payloadType.value,
      passthrough: passthrough.value,
      timeout: timeout.value,
      ...(active.value
        ? { remoteAddr: remote.value }
        : { ip: ip.value, port: port.value, multiplex: multiplex.value }),
    });
    emit("opened", await res.json());
  } catch (e) {
    error.value =
      e instanceof TypeError
        ? "连接中断，请刷新列表确认是否已创建。"
        : (e as Error).message;
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <dialog
    ref="dialog"
    aria-labelledby="gb-new"
    @cancel.prevent="!busy && emit('cancel')"
  >
    <form class="sheet" @submit.prevent="submit">
      <header>
        <h2 id="gb-new">新建国标收流</h2>
        <button
          class="icon"
          type="button"
          :disabled="busy"
          aria-label="取消新建"
          @click="emit('cancel')"
        >
          <X :size="17" />
        </button>
      </header>
      <p>创建临时媒体会话，不写入配置文件。设备注册和点播由 SIP 平台负责。</p>
      <fieldset :disabled="busy">
        <label
          >流名称<input
            v-model.trim="stream"
            required
            autofocus
            placeholder="gb/cam01"
        /></label>
        <div class="pair">
          <label
            >传输模式<select v-model="transport">
              <option
                v-for="(label, key) in transports"
                :key="key"
                :value="key"
              >
                {{ label }}
              </option>
            </select></label
          >
          <label
            >RTP 载荷类型（PT）<input
              v-model.number="payloadType"
              required
              type="number"
              min="96"
              max="127"
          /></label>
        </div>
        <template v-if="active">
          <label
            >对端地址<input
              v-model.trim="remote"
              required
              placeholder="192.0.2.10:30000"
          /></label>
          <small
            >填入设备监听的 IP 和端口。服务器将主动连接，不共享本地端口。</small
          >
        </template>
        <template v-else>
          <div class="pair">
            <label
              >监听 IP<input v-model.trim="ip" required placeholder="127.0.0.1"
            /></label>
            <label
              >监听端口<input
                v-model.number="port"
                required
                type="number"
                min="0"
                max="65535"
            /></label>
          </div>
          <small
            >接入摄像头请将 127.0.0.1 换成设备可达的本机 IP。端口填 0
            自动分配。</small
          >
        </template>
        <div class="pair">
          <label
            >SSRC<input
              v-model.trim="ssrc"
              inputmode="numeric"
              placeholder="留空自动生成"
          /></label>
          <label
            >空闲超时（秒）<input
              v-model.number="timeout"
              required
              type="number"
              min="0"
              max="4294967295"
          /></label>
        </div>
        <small>超时未收到匹配的 RTP 包时自动关闭。填 0 不回收。</small>
        <template v-if="!active">
          <label class="share"
            ><input type="checkbox" v-model="multiplex" />按 SSRC
            复用端口</label
          >
          <small v-if="multiplex"
            >多路使用相同的 IP、传输模式和端口（可均填 0），每路使用不同的
            SSRC。</small
          >
        </template>
        <label class="share"
          ><input type="checkbox" v-model="passthrough" />原始 PS/RTP
          透传</label
        >
        <small v-if="passthrough"
          >保留 PS 载荷，可通过 RTSP
          读取或级联转发。需关闭录制，网页无法预览。</small
        >
      </fieldset>
      <p v-if="error" class="warning" role="alert">{{ error }}</p>
      <footer>
        <button type="button" :disabled="busy" @click="emit('cancel')">
          取消
        </button>
        <button type="submit" class="primary" :disabled="busy">
          <Cctv :size="16" />{{ busy ? "正在创建…" : "开启收流" }}
        </button>
      </footer>
    </form>
  </dialog>
</template>

<style scoped>
.pair {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
}
input:not([type="checkbox"]),
select {
  display: block;
  width: 100%;
  background: var(--inset);
  border: 1px solid var(--line);
  border-radius: 10px;
  padding: 10px;
  margin-top: 5px;
  font-weight: 400;
}
small {
  display: block;
  margin-top: 6px;
}
.share {
  display: flex;
  gap: 8px;
  align-items: center;
}
.share input {
  width: 16px;
  height: 16px;
  accent-color: var(--accent);
}
footer {
  margin-top: 22px;
  display: flex;
  justify-content: flex-end;
  gap: 22px;
}
@media (max-width: 480px) {
  .sheet {
    padding: 18px;
  }
  input:not([type="checkbox"]),
  select {
    font-size: 16px;
    padding: 8px;
  }
}
@media (max-width: 365px) {
  .pair {
    grid-template-columns: minmax(0, 1fr);
    gap: 0;
  }
}
@media (max-height: 800px), (max-width: 365px) {
  footer {
    position: sticky;
    bottom: -1px;
    background: var(--paper);
    border-top: 1px solid var(--line);
    padding-block: 12px;
    margin-top: 12px;
  }
  input,
  select {
    scroll-margin-bottom: 70px;
  }
}
</style>
