// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style license in the LICENSE file.

import AppKit

struct Connection: Encodable {
    let host: String
    let service: String
    let ticket: String
    var approved = false

    init?(_ url: URL) {
        guard let parts = URLComponents(url: url, resolvingAgainstBaseURL: false),
              parts.scheme == "yeet-connect", parts.user == nil, parts.password == nil,
              parts.port == nil, parts.query == nil, let host = parts.host, host.count <= 253,
              host.range(of: #"^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+ts\.net$"#, options: .regularExpression) != nil,
              parts.percentEncodedPath.range(of: #"^/[a-z]([a-z0-9-]{0,61}[a-z0-9])?$"#, options: .regularExpression) != nil,
              let ticket = parts.percentEncodedFragment,
              ticket.range(of: #"^[A-Z2-7]{26,64}$"#, options: .regularExpression) != nil
        else { return nil }
        self.host = host
        service = String(parts.percentEncodedPath.dropFirst())
        self.ticket = ticket
    }
}

final class Launcher: NSObject, NSApplicationDelegate {
    private var sessions = Set<Process>()
    private var pending = [Connection]()
    private var presenting = false

    func application(_ application: NSApplication, open urls: [URL]) {
        pending.append(contentsOf: urls.compactMap(Connection.init))
        guard !presenting else { return }
        presenting = true
        while !pending.isEmpty {
            var request = pending.removeFirst()
            let alert = NSAlert()
            alert.messageText = "Connect to \(request.service)?"
            alert.informativeText = "\(request.host)\nThe dashboard tab on this Mac will control this VM shell using your local SSH identity."
            alert.addButton(withTitle: "Connect")
            alert.addButton(withTitle: "Cancel").keyEquivalent = "\u{1b}"
            NSApp.activate(ignoringOtherApps: true)
            request.approved = alert.runModal() == .alertFirstButtonReturn
            do { try launch(request) } catch { NSAlert(error: error).runModal() }
        }
        presenting = false
        finishIfIdle()
    }

    private func launch(_ request: Connection) throws {
        guard let worker = Bundle.main.url(forAuxiliaryExecutable: "connect-client"),
              let cli = Bundle.main.object(forInfoDictionaryKey: "YeetExecutable") as? String
        else { throw NSError(domain: "Yeet Connect", code: 1, userInfo: [NSLocalizedDescriptionKey: "Reinstall Yeet Connect to locate the CLI."]) }
        let process = Process(), input = Pipe(), errors = Pipe()
        process.executableURL = worker
        process.arguments = [cli]
        process.currentDirectoryURL = FileManager.default.homeDirectoryForCurrentUser
        process.standardInput = input
        process.standardError = errors
        process.terminationHandler = { [weak self] finished in
            DispatchQueue.main.async {
                self?.sessions.remove(finished)
                if finished.terminationStatus != 0 && request.approved {
                    let alert = NSAlert()
                    alert.messageText = "Couldn’t connect to \(request.service)"
                    alert.informativeText = String(decoding: errors.fileHandleForReading.readDataToEndOfFile(), as: UTF8.self)
                    alert.runModal()
                }
                self?.finishIfIdle()
            }
        }
        try process.run()
        sessions.insert(process)
        try input.fileHandleForWriting.write(contentsOf: JSONEncoder().encode(request))
        try input.fileHandleForWriting.close()
    }
    private func finishIfIdle() {
        if !presenting && sessions.isEmpty { NSApp.terminate(nil) }
    }
}

let app = NSApplication.shared
let launcher = Launcher()
app.delegate = launcher
app.setActivationPolicy(.accessory)
app.run()
