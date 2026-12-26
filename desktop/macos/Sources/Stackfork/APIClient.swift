import Foundation

/// The dashboard the app started: its URL and token, from the ready line only.
struct DashboardEndpoint: Equatable, Sendable {
    let baseURL: URL
    let token: String

    init?(_ ready: ReadyLine) {
        guard let url = URL(string: ready.url) else { return nil }
        baseURL = url
        token = ready.token
    }

    /// The dashboard's own origin, as the page sends it.
    var origin: String {
        "\(baseURL.scheme ?? "http")://\(baseURL.host ?? "127.0.0.1"):\(baseURL.port ?? 80)"
    }
}

/// The branches as the page draws them. The dashboard chose the order, the
/// words, the fold and the colours: the panel shows them and decides nothing.
struct EnvironmentsResponse: Decodable, Equatable, Sendable {
    /// The dashboard's decision about a branch: its state, the reason and what
    /// can be done now.
    struct View: Decodable, Equatable, Sendable {
        struct Action: Decodable, Equatable, Sendable {
            let id: String
            let label: String
            let url: String?
        }

        let state: String
        let tone: String
        let glyph: String
        let label: String
        let reason: String?
        let problem: String?
        let blocked: String?
        let actions: [Action]?
    }

    struct Branch: Decodable, Equatable, Sendable {
        let project: String
        let branch: String
        /// The colour, 1 to 4. The trunk has none.
        let lane: Int?
        /// `on`, `sleep` or `off`.
        let node: String
        let view: View
        /// The ids of the actions that a row shows, in its order.
        let buttons: [String]?
    }

    struct Repo: Decodable, Equatable, Sendable {
        let name: String
        let path: String
        let summary: String
        let branches: [Branch]
        /// Stopped branches that share one line.
        let folded: [Branch]?
    }

    let running: Int
    let total: Int
    /// `running`, `idle` (nothing asks it, so that it can sleep) or `silent`.
    let docker: String
    /// Missing while the proxy is stopped.
    let proxyPort: Int?
    let repos: [Repo]

    enum CodingKeys: String, CodingKey {
        case running, total, docker, repos, proxyPort = "proxy_port"
    }
}

enum InstanceAction: String, Sendable {
    case up, down
}

enum ActionOutcome: Equatable, Sendable {
    case done(String)
    /// 409: the dashboard runs another action for this instance.
    case alreadyRunning
    /// `ok: false` or another error status, with the dashboard's message.
    case failed(String)
    /// 403: the token changed; wait for the next ready line instead of retrying.
    case tokenChanged
    /// Another 403 (`origin not allowed`, a `Host` refusal): not a token change.
    case refused(String)
    case transport(String)
}

/// The app is a client of the dashboard like the page is (D8). It uses exactly
/// two endpoints and sends the headers the page sends.
final class APIClient: Sendable {
    let endpoint: DashboardEndpoint
    private let session: URLSession

    init(endpoint: DashboardEndpoint, session: URLSession? = nil) {
        self.endpoint = endpoint
        if let session {
            self.session = session
        } else {
            let configuration = URLSessionConfiguration.ephemeral
            configuration.connectionProxyDictionary = [:] // loopback only, never a proxy
            self.session = URLSession(configuration: configuration)
        }
    }

    private func url(_ path: String) -> URL {
        URL(string: path, relativeTo: endpoint.baseURL)!.absoluteURL
    }

    func fetchEnvironments() async throws -> EnvironmentsResponse {
        var request = URLRequest(url: url("/api/environments"))
        request.httpMethod = "GET"
        request.timeoutInterval = 10
        let (data, response) = try await session.data(for: request)
        guard (response as? HTTPURLResponse)?.statusCode == 200 else { throw URLError(.badServerResponse) }
        return try JSONDecoder().decode(EnvironmentsResponse.self, from: data)
    }

    func perform(_ action: InstanceAction, project: String) async -> ActionOutcome {
        struct Body: Encodable { let action: String; let project: String }
        var request = URLRequest(url: url("/api/actions"))
        request.httpMethod = "POST"
        // The dashboard waits up to 15 minutes for a running action to end.
        request.timeoutInterval = 16 * 60
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        request.setValue(endpoint.token, forHTTPHeaderField: "X-Stackfork-Token")
        request.setValue(endpoint.origin, forHTTPHeaderField: "Origin")
        request.httpBody = try? JSONEncoder().encode(Body(action: action.rawValue, project: project))
        do {
            let (data, response) = try await session.data(for: request)
            let status = (response as? HTTPURLResponse)?.statusCode ?? 0
            switch status {
            case 409: return .alreadyRunning
            case 403:
                let text = String(decoding: data, as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines)
                return text.contains("token") ? .tokenChanged : .refused(text.isEmpty ? "forbidden" : text)
            default: break
            }
            struct Reply: Decodable { let ok: Bool?; let message: String? }
            let reply = try? JSONDecoder().decode(Reply.self, from: data)
            if status == 200, reply?.ok == true { return .done(reply?.message ?? "") }
            let text = reply?.message ?? String(decoding: data, as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines)
            return .failed(text.isEmpty ? "The dashboard answered \(status)." : text)
        } catch {
            return .transport(error.localizedDescription)
        }
    }
}
