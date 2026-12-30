import type { GBSession, Status, Stream } from "./data";

export const transports: Record<string, string> = {
  udp: "UDP",
  "tcp-passive": "TCP 被动",
  "tcp-active": "TCP 主动",
};

function receiver(name: string, path?: Stream, session?: GBSession) {
  const stats = path?.source?.gb28181;
  const local = session?.localAddr || stats?.localAddr || "";
  const transport = session?.transport || stats?.transport;
  const online = session?.online ?? path?.online;
  const waiting = stats?.waitingKeyFrame ?? session?.waitingKeyFrame;
  const port =
    session?.port ??
    (local ? Number(local.slice(local.lastIndexOf(":") + 1)) : 0);
  const ssrc =
    session?.ssrc ??
    (stats?.ssrc != null ? String(stats.ssrc).padStart(10, "0") : "");
  return {
    key: session?.id ?? "static:" + name,
    name,
    session,
    stats,
    path,
    local,
    port,
    ssrc,
    online,
    remote: session?.remoteAddr || stats?.remoteAddr,
    transport: transport ? transports[transport] : "—",
    shared: session?.multiplex ?? stats?.multiplex,
    payloadType: session?.payloadType ?? stats?.payloadType,
    passthrough: session?.passthrough ?? stats?.passthrough,
    waiting,
    state: waiting
      ? "等关键帧"
      : online
        ? "收流中"
        : local
          ? "等待推流"
          : "未连接",
  };
}

export function receivers(status: Status) {
  if (!status.gb28181) return [];
  const paths = new Map(
    status.paths
      ?.filter((p) => p.source?.type === "gb28181Source")
      .map((p) => [p.name, p]),
  );
  const rows = status.gb28181.map((session) => {
    const path = paths.get(session.stream);
    paths.delete(session.stream);
    return receiver(session.stream, path, session);
  });
  for (const [name, path] of paths) rows.push(receiver(name, path));
  return rows;
}

// The SDP is a media example for an external SIP platform, never a signaling request.
export function sdp(s: GBSession) {
  const host = s.localAddr
    .slice(0, s.localAddr.lastIndexOf(":"))
    .replace(/^\[|\]$/g, "");
  const ipv6 = host.includes(":");
  const ip = host === "::" || host === "0.0.0.0" ? "<媒体服务器IP>" : host;
  const active = s.transport === "tcp-active";
  const tcp = s.transport !== "udp";
  return (
    [
      "c=IN " + (ipv6 ? "IP6 " : "IP4 ") + ip,
      "m=video " +
        (active ? 9 : s.port) +
        (tcp ? " TCP/RTP/AVP" : " RTP/AVP") +
        " " +
        s.payloadType,
      "a=recvonly",
      "a=rtpmap:" + s.payloadType + " PS/90000",
      ...(tcp
        ? ["a=setup:" + (active ? "active" : "passive"), "a=connection:new"]
        : []),
      "y=" + s.ssrc,
    ].join("\r\n") + "\r\n"
  );
}

export async function changeReceiver(action: "open" | "close", body: object) {
  const res = await fetch("/gb28181/" + action, {
    method: "POST",
    headers: { "Content-Type": "application/json", "X-MediaMTX-GB28181": "1" },
    body: JSON.stringify(body),
  });
  if (res.ok) return res;
  if (res.status === 401 || res.status === 403)
    throw new Error("需要管理员权限，请重新登录。");
  if (res.status === 404) throw new Error("该会话已结束，请查看最新列表。");
  if (res.status === 409 && action === "close")
    throw new Error("同名会话已更换，未执行关闭。");
  if (res.status === 409 || res.status === 400) {
    const detail = (await res.text()).trim();
    const hint =
      res.status === 409
        ? "无法建立会话，请检查流名、端口、SSRC 占用或对端连接。"
        : "请检查流名、地址及收流参数。";
    throw new Error(hint + " " + detail);
  }
  throw new Error("服务暂时不可用，请刷新会话列表。");
}
