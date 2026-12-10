package com.amo.chat;

import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.InetSocketAddress;
import java.net.Socket;
import java.net.URI;
import java.security.SecureRandom;

import javax.net.ssl.SSLParameters;
import javax.net.ssl.SSLSocket;
import javax.net.ssl.SSLSocketFactory;

/**
 * 极简 WebSocket 客户端（只为「后台收消息」这一件事服务，不通用）。
 *
 * 为什么手写：加 OkHttp 会让 APK 变大一倍，而我们只需要「连上、读文本帧、发 ping」。
 * 协议部分（RFC 6455）就这些：
 *   - 握手：HTTP Upgrade + Sec-WebSocket-Key
 *   - 帧头：FIN/opcode + mask/len(+扩展长度) + 4 字节 mask
 *   - 客户端发出的帧必须加 mask，服务端发来的不加
 *   - 收到 ping 要回 pong
 *
 * 注意 TLS：服务器是裸 IP + Let's Encrypt 的 IP 证书，所以必须开
 * `setEndpointIdentificationAlgorithm("HTTPS")` 才会做校验（Java 的 SSLSocket
 * 默认不校验主机名，等于白给）。
 */
class WsClient {

    private static final int OP_TEXT = 0x1;
    private static final int OP_CLOSE = 0x8;
    private static final int OP_PING = 0x9;
    private static final int OP_PONG = 0xA;

    private final boolean tls;
    private final String host;
    private final int port;
    private final String path;

    private Socket raw;
    private InputStream in;
    private OutputStream out;
    private volatile boolean closed = false;
    private final SecureRandom rnd = new SecureRandom();

    WsClient(String url) throws Exception {
        URI u = new URI(url);
        String scheme = u.getScheme() == null ? "ws" : u.getScheme().toLowerCase();
        tls = scheme.equals("wss");
        host = u.getHost();
        port = u.getPort() > 0 ? u.getPort() : (tls ? 443 : 80);
        String p = u.getRawPath() == null || u.getRawPath().isEmpty() ? "/" : u.getRawPath();
        path = u.getRawQuery() == null ? p : p + "?" + u.getRawQuery();
    }

    void connect(int timeoutMs) throws Exception {
        if (tls) {
            SSLSocketFactory f = (SSLSocketFactory) SSLSocketFactory.getDefault();
            SSLSocket s = (SSLSocket) f.createSocket();
            SSLParameters sp = s.getSSLParameters();
            sp.setEndpointIdentificationAlgorithm("HTTPS");   // 校验证书里的 IP/SAN
            s.setSSLParameters(sp);
            s.connect(new InetSocketAddress(host, port), timeoutMs);
            // ★ 必须在 startHandshake 之前设 SO_TIMEOUT：
            //   connect 的 timeout 只管 TCP 建连，TLS 握手是之后的读操作。
            //   不设的话握手可能永远挂着 —— 后台轮询线程就此死掉，
            //   表现是"服务在跑、通知不来、服务端一条请求都收不到"。
            s.setSoTimeout(timeoutMs);
            s.startHandshake();
            raw = s;
        } else {
            raw = new Socket();
            raw.connect(new InetSocketAddress(host, port), timeoutMs);
        }
        raw.setSoTimeout(timeoutMs);
        raw.setTcpNoDelay(true);
        in = raw.getInputStream();
        out = raw.getOutputStream();
        handshake();
    }

    private String keyGen() {
        byte[] b = new byte[16];
        rnd.nextBytes(b);
        return android.util.Base64.encodeToString(b, android.util.Base64.NO_WRAP);
    }

    private void handshake() throws Exception {
        String key = keyGen();
        String req = "GET " + path + " HTTP/1.1\r\n"
                + "Host: " + host + (port == 80 || port == 443 ? "" : ":" + port) + "\r\n"
                + "Upgrade: websocket\r\n"
                + "Connection: Upgrade\r\n"
                + "Sec-WebSocket-Key: " + key + "\r\n"
                + "Sec-WebSocket-Version: 13\r\n"
                + "User-Agent: amo-notify\r\n\r\n";
        out.write(req.getBytes("UTF-8"));
        out.flush();

        // 读响应头
        ByteArrayOutputStream buf = new ByteArrayOutputStream();
        int b;
        while ((b = in.read()) != -1) {
            buf.write(b);
            byte[] a = buf.toByteArray();
            int n = a.length;
            if (n >= 4 && a[n - 4] == '\r' && a[n - 3] == '\n' && a[n - 2] == '\r' && a[n - 1] == '\n') break;
            if (n > 16384) throw new IOException("握手响应过长");
        }
        String head = new String(buf.toByteArray(), "UTF-8");
        String first = head.split("\r\n")[0];
        if (!first.contains("101")) {
            throw new IOException("握手失败: " + first);
        }
    }

    /** 读一条消息；控制帧（ping）在这里就地回 pong，返回 null；文本返回内容 */
    String readText() throws IOException {
        while (true) {
            int b1 = readByte();
            int b2 = readByte();
            int opcode = b1 & 0x0F;
            boolean masked = (b2 & 0x80) != 0;
            long len = b2 & 0x7F;
            if (len == 126) {
                len = ((readByte() & 0xFF) << 8) | (readByte() & 0xFF);
            } else if (len == 127) {
                len = 0;
                for (int i = 0; i < 8; i++) len = (len << 8) | (readByte() & 0xFF);
            }
            byte[] mask = null;
            if (masked) {
                mask = readN(4);
            }
            if (len > 8 * 1024 * 1024) throw new IOException("帧过大: " + len);
            byte[] payload = readN((int) len);
            if (mask != null && mask.length == 4) {
                for (int i = 0; i < payload.length; i++) payload[i] ^= mask[i % 4];
            }
            if (opcode == OP_CLOSE) {
                throw new IOException("服务端关闭连接");
            }
            if (opcode == OP_PING) {
                sendFrame(OP_PONG, payload);
                continue;
            }
            if (opcode == OP_PONG) continue;
            if (opcode == OP_TEXT) {
                return new String(payload, "UTF-8");
            }
            // 二进制/继续帧：我们不用，忽略
        }
    }

    void sendPing() throws IOException {
        sendFrame(OP_PING, new byte[0]);
    }

    private synchronized void sendFrame(int opcode, byte[] payload) throws IOException {
        ByteArrayOutputStream f = new ByteArrayOutputStream();
        f.write(0x80 | opcode);
        byte[] mask = new byte[4];
        rnd.nextBytes(mask);
        int n = payload.length;
        if (n < 126) {
            f.write(0x80 | n);
        } else if (n < 65536) {
            f.write(0x80 | 126);
            f.write((n >> 8) & 0xFF);
            f.write(n & 0xFF);
        } else {
            f.write(0x80 | 127);
            for (int i = 7; i >= 0; i--) f.write((int) (((long) n >> (8 * i)) & 0xFF));
        }
        f.write(mask, 0, 4);
        byte[] outBytes = new byte[n];
        for (int i = 0; i < n; i++) outBytes[i] = (byte) (payload[i] ^ mask[i % 4]);
        f.write(outBytes, 0, n);
        out.write(f.toByteArray());
        out.flush();
    }

    private int readByte() throws IOException {
        int b = in.read();
        if (b < 0) throw new IOException("连接已断开");
        return b;
    }

    private byte[] readN(int n) throws IOException {
        byte[] b = new byte[n];
        int off = 0;
        while (off < n) {
            int r = in.read(b, off, n - off);
            if (r < 0) throw new IOException("连接已断开");
            off += r;
        }
        return b;
    }

    void setTimeout(int ms) throws IOException {
        if (raw != null) raw.setSoTimeout(ms);
    }

    void close() {
        closed = true;
        try {
            if (raw != null) raw.close();
        } catch (Exception ignored) {
        }
    }

    boolean isClosed() {
        return closed;
    }
}
