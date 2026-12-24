// Claude Voice — resident player for voicenotify TTS.
//
// SoundSource/ARK attaches its per-process volume tap ~0.5s after a process
// starts audio IO, so a fresh `afplay` per notification leaks its opening at
// the device's raw level every time. One long-lived process gets tapped once
// and stays tapped, and shows up in SoundSource as its own "Claude Voice" app.
//
// Protocol (unix socket, one request per connection):
//   -> {"path": "/abs/file.mp3", "vol": 0.3}\n
//   <- "playing\n" once playback has started, then "ok\n" when it finishes
//      (or "err <reason>\n" at either point). A caller that never sees
//      "playing" knows this file was not played and may play it elsewhere.
// Requests are served one at a time, so callers keep their play-in-order
// semantics.
//
// It runs as an AppKit .accessory app (no Dock icon) because SoundSource only
// lists processes LaunchServices knows as apps; a bare AVFoundation process
// plays unattributed and SoundSource never taps it.

import AppKit
import AVFoundation
import Foundation

let socketPath = ProcessInfo.processInfo.environment["CLAUDE_VOICE_SOCKET"] ?? "/tmp/claude-voice-player.sock"

func log(_ msg: String) {
    let ts = ISO8601DateFormatter().string(from: Date())
    FileHandle.standardError.write("\(ts) \(msg)\n".data(using: .utf8)!)
}

struct Request: Decodable {
    let path: String
    let vol: Float?
}

func play(_ req: Request, started: () -> Void) -> String {
    let url = URL(fileURLWithPath: req.path)
    let player: AVAudioPlayer
    do {
        player = try AVAudioPlayer(contentsOf: url)
    } catch {
        return "err open: \(error.localizedDescription)"
    }
    player.volume = max(0, min(1, req.vol ?? 1))
    guard player.play() else { return "err play() returned false" }
    started()
    let deadline = Date().addingTimeInterval(player.duration + 5)
    while player.isPlaying {
        if Date() > deadline {
            player.stop()
            return "err timeout"
        }
        Thread.sleep(forTimeInterval: 0.05)
    }
    return "ok"
}

func readLine(_ fd: Int32) -> String? {
    var data = Data()
    var byte: UInt8 = 0
    while data.count < 64 * 1024 {
        let n = read(fd, &byte, 1)
        if n <= 0 { break }
        if byte == 0x0A { return String(data: data, encoding: .utf8) }
        data.append(byte)
    }
    return data.isEmpty ? nil : String(data: data, encoding: .utf8)
}

func send(_ fd: Int32, _ line: String) {
    _ = (line + "\n").withCString { write(fd, $0, strlen($0)) }
}

func serve(_ fd: Int32) {
    defer { close(fd) }
    // A client that connects but never finishes its line must not stall the
    // queue behind it.
    var tv = timeval(tv_sec: 5, tv_usec: 0)
    setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &tv, socklen_t(MemoryLayout<timeval>.size))
    guard let line = readLine(fd) else { return }
    let reply: String
    if let req = try? JSONDecoder().decode(Request.self, from: Data(line.utf8)) {
        reply = play(req) { send(fd, "playing") }
        if reply != "ok" { log("\(reply) path=\(req.path)") }
    } else {
        reply = "err bad request"
        log("\(reply): \(line.prefix(200))")
    }
    send(fd, reply)
}

func listenLoop() -> Never {
    unlink(socketPath)
    let sock = socket(AF_UNIX, SOCK_STREAM, 0)
    guard sock >= 0 else { log("socket() failed errno=\(errno)"); exit(1) }
    var addr = sockaddr_un()
    addr.sun_family = sa_family_t(AF_UNIX)
    let pathBytes = Array(socketPath.utf8)
    guard pathBytes.count < MemoryLayout.size(ofValue: addr.sun_path) else {
        log("socket path too long: \(socketPath)"); exit(1)
    }
    withUnsafeMutableBytes(of: &addr.sun_path) { buf in
        for (i, b) in pathBytes.enumerated() { buf[i] = b }
    }
    let bound = withUnsafePointer(to: &addr) {
        $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
            bind(sock, $0, socklen_t(MemoryLayout<sockaddr_un>.size))
        }
    }
    guard bound == 0 else { log("bind(\(socketPath)) failed errno=\(errno)"); exit(1) }
    chmod(socketPath, 0o600)
    guard listen(sock, 16) == 0 else { log("listen() failed errno=\(errno)"); exit(1) }
    log("listening on \(socketPath)")
    while true {
        let fd = accept(sock, nil, nil)
        if fd < 0 { continue }
        serve(fd)
    }
}

if CommandLine.arguments.contains("--version") {
    print("claude-voice 1")
    exit(0)
}
signal(SIGPIPE, SIG_IGN)
Thread.detachNewThread { listenLoop() }
let app = NSApplication.shared
app.setActivationPolicy(.accessory)
app.run()
