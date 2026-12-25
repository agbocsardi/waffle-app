import Foundation
import Network

/// A tiny loopback HTTP server that serves the local playlist, the init and the
/// segments, all from memory.
///
/// AVFoundation plays HLS with a system helper other than the app: the app's
/// `AVAssetResourceLoaderDelegate` is never asked for the media segments, only
/// for the playlist on some routes, so a custom URL scheme stalls on the first
/// segment (measured on the simulator; see `spec/media.md`). A plain
/// `http://127.0.0.1` URL does reach the app's own process, so the bytes come
/// from here instead.
///
/// It is bound to loopback on a random port, and only answers paths under one
/// random token, so nothing else on the machine can ask it for the demo.
final class EncryptedMediaServer: @unchecked Sendable {
    private let listener: NWListener
    private let session: EncryptedMediaSession
    private let token = UUID().uuidString.replacingOccurrences(of: "-", with: "")
    private let queue = DispatchQueue(label: "app.waffle.encrypted-media")
    private var activeConnections: [ObjectIdentifier: NWConnection] = [:]
    private var port: UInt16 = 0

    private init(listener: NWListener, session: EncryptedMediaSession) {
        self.listener = listener
        self.session = session
    }

    /// Starts the server on a free loopback port and returns once it accepts
    /// connections, so `playlistURL` is usable at once.
    static func start(session: EncryptedMediaSession) async throws -> EncryptedMediaServer {
        let parameters = NWParameters.tcp
        // Loopback only: the demo never leaves the device, and binding here
        // avoids the local-network permission iOS asks for other hosts.
        parameters.requiredLocalEndpoint = .hostPort(host: .ipv4(.loopback), port: .any)
        parameters.allowLocalEndpointReuse = true
        let listener = try NWListener(using: parameters)
        let server = EncryptedMediaServer(listener: listener, session: session)
        try await server.run()
        return server
    }

    /// `http://127.0.0.1:<port>/<token>/playlist.m3u8`.
    var playlistURL: URL {
        // The port is set before this is reachable: `start` returns after
        // `.ready`.
        URL(string: "http://127.0.0.1:\(port)/\(token)/\(EncryptedMediaSession.playlistName)")!
    }

    func stop() {
        listener.cancel()
        queue.async { [weak self] in
            guard let self else { return }
            for connection in self.activeConnections.values {
                connection.cancel()
            }
            self.activeConnections.removeAll()
        }
    }

    // MARK: - Listener

    private func run() async throws {
        try await withCheckedThrowingContinuation { continuation in
            let gate = ContinuationGate(continuation)
            listener.stateUpdateHandler = { [weak self] state in
                switch state {
                case .ready:
                    if let port = self?.listener.port?.rawValue {
                        self?.port = port
                    }
                    gate.resume()
                case .failed(let error), .waiting(let error):
                    gate.resume(throwing: error)
                default:
                    break
                }
            }
            listener.newConnectionHandler = { [weak self] connection in
                self?.accept(connection)
            }
            listener.start(queue: queue)
        }
    }

    // MARK: - Requests

    private func accept(_ connection: NWConnection) {
        let id = ObjectIdentifier(connection)
        activeConnections[id] = connection
        connection.stateUpdateHandler = { [weak self] state in
            if case .cancelled = state {
                self?.activeConnections.removeValue(forKey: id)
            } else if case .failed = state {
                self?.activeConnections.removeValue(forKey: id)
            }
        }
        connection.start(queue: queue)
        let reader = ConnectionReader(connection)
        receive(reader)
    }

    /// Accumulates until the request head is complete. AVFoundation sends its
    /// requests in one write on loopback, but a read can still split one.
    private func receive(_ reader: ConnectionReader) {
        reader.connection.receive(minimumIncompleteLength: 1, maximumLength: 64 * 1024) {
            [weak self] data, _, isComplete, error in
            guard let self else {
                reader.connection.cancel()
                return
            }
            if let data {
                reader.buffer.append(data)
            }
            if let end = reader.buffer.range(of: Data("\r\n\r\n".utf8)) {
                let head = String(decoding: reader.buffer[..<end.lowerBound], as: UTF8.self)
                self.respond(to: head, on: reader.connection)
                return
            }
            if isComplete || error != nil || reader.buffer.count > 256 * 1024 {
                reader.connection.cancel()
                return
            }
            self.receive(reader)
        }
    }

    private func respond(to head: String, on connection: NWConnection) {
        let lines = head.components(separatedBy: "\r\n")
        let request = lines.first?.split(separator: " ") ?? []
        guard request.count >= 2 else {
            send(status: 400, reason: "Bad Request", type: "text/plain", body: Data(), on: connection)
            return
        }
        let method = String(request[0])
        let path = String(request[1])
        var range: String?
        for line in lines.dropFirst() {
            guard let colon = line.firstIndex(of: ":") else { continue }
            if line[..<colon].lowercased() == "range" {
                range = line[line.index(after: colon)...].trimmingCharacters(in: .whitespaces)
            }
        }

        let prefix = "/\(token)/"
        guard path.hasPrefix(prefix) else {
            send(status: 404, reason: "Not Found", type: "text/plain", body: Data(), on: connection)
            return
        }
        let name = String(path.dropFirst(prefix.count))

        Task { [session] in
            do {
                let body: Data?
                let type: String
                if name == EncryptedMediaSession.playlistName {
                    body = await session.playlist().data(using: .utf8)
                    type = "application/vnd.apple.mpegurl"
                } else {
                    body = try await session.bytes(named: name)
                    type = "video/iso.segment"
                }
                guard let body else {
                    send(status: 404, reason: "Not Found", type: "text/plain", body: Data(), on: connection)
                    return
                }
                send(
                    status: 200,
                    reason: "OK",
                    type: type,
                    body: body,
                    range: range,
                    headOnly: method == "HEAD",
                    on: connection
                )
            } catch {
                send(status: 500, reason: "Internal Server Error", type: "text/plain", body: Data(), on: connection)
            }
        }
    }

    // MARK: - Responses

    private func send(
        status: Int,
        reason: String,
        type: String,
        body: Data,
        range: String? = nil,
        headOnly: Bool = false,
        on connection: NWConnection
    ) {
        var status = status
        var reason = reason
        var payload = body
        var contentRange: String?
        if let range, status == 200, let asked = parse(range: range, of: body.count) {
            payload = body.subdata(in: asked)
            contentRange = "bytes \(asked.lowerBound)-\(asked.upperBound - 1)/\(body.count)"
            status = 206
            reason = "Partial Content"
        } else if range != nil, status == 200 {
            let response = head(status: 416, reason: "Range Not Satisfiable", type: type, length: 0, extra: [
                ("Content-Range", "bytes */\(body.count)"),
            ])
            connection.send(content: response, completion: .contentProcessed { _ in connection.cancel() })
            return
        }

        var extra: [(String, String)] = []
        if let contentRange {
            extra.append(("Content-Range", contentRange))
        }
        var response = head(status: status, reason: reason, type: type, length: payload.count, extra: extra)
        if !headOnly {
            response.append(payload)
        }
        connection.send(content: response, completion: .contentProcessed { _ in connection.cancel() })
    }

    private func head(
        status: Int,
        reason: String,
        type: String,
        length: Int,
        extra: [(String, String)]
    ) -> Data {
        var lines = [
            "HTTP/1.1 \(status) \(reason)",
            "Content-Type: \(type)",
            "Content-Length: \(length)",
            "Accept-Ranges: bytes",
            "Cache-Control: no-store",
            "Connection: close",
        ]
        lines.append(contentsOf: extra.map { "\($0.0): \($0.1)" })
        return Data((lines.joined(separator: "\r\n") + "\r\n\r\n").utf8)
    }

    /// `bytes=a-b`, `bytes=a-` or `bytes=-n` → the slice to serve. nil when the
    /// range is unusable, which the caller answers with 416.
    private func parse(range: String, of count: Int) -> Range<Int>? {
        guard range.hasPrefix("bytes=") else { return nil }
        let spec = range.dropFirst("bytes=".count)
        // Only one range is ever used for HLS; a list is answered with its first.
        let part = spec.split(separator: ",").first.map(String.init) ?? ""
        let bounds = part.split(separator: "-", omittingEmptySubsequences: false)
        guard bounds.count == 2, count > 0 else { return nil }
        if bounds[0].isEmpty {
            guard let length = Int(bounds[1]), length > 0 else { return nil }
            return max(0, count - length)..<count
        }
        guard let start = Int(bounds[0]), start < count else { return nil }
        guard !bounds[1].isEmpty else { return start..<count }
        guard let last = Int(bounds[1]), last >= start else { return nil }
        return start..<(min(last, count - 1) + 1)
    }
}

/// Resumes the start continuation exactly once: the listener can move through
/// more than one state before it is ready.
private final class ContinuationGate: @unchecked Sendable {
    private let lock = NSLock()
    private var continuation: CheckedContinuation<Void, Error>?

    init(_ continuation: CheckedContinuation<Void, Error>) {
        self.continuation = continuation
    }

    func resume(throwing error: Error? = nil) {
        lock.lock()
        let continuation = self.continuation
        self.continuation = nil
        lock.unlock()
        if let error {
            continuation?.resume(throwing: error)
        } else {
            continuation?.resume()
        }
    }
}

/// One connection's accumulated request bytes. Only touched on the server's
/// serial queue.
private final class ConnectionReader: @unchecked Sendable {
    let connection: NWConnection
    var buffer = Data()

    init(_ connection: NWConnection) {
        self.connection = connection
    }
}
