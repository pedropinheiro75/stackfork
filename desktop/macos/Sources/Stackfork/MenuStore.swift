import Foundation

/// The dashboard as the menu needs it. The tests answer in its place.
protocol MenuSource: AnyObject, Sendable {
    func fetchEnvironments() async throws -> EnvironmentsResponse
    func perform(_ action: InstanceAction, project: String) async -> ActionOutcome
}

extension APIClient: MenuSource {}

/// The state of the menu and the requests that change it.
@MainActor
final class MenuStore {
    var state = MenuState() { didSet { if state != oldValue { changed(state) } } }
    /// While the menu is closed nothing is asked (D10).
    var isOpen = false

    private let changed: (MenuState) -> Void
    private var source: (any MenuSource)?
    /// Numbers the requests: an answer that comes after a newer one is dropped.
    private var asked = 0, answered = 0

    init(changed: @escaping (MenuState) -> Void) { self.changed = changed }

    /// Another dashboard answers from now on. What the old one still says, and
    /// what was asked of it, is not about this one.
    func connect(_ source: any MenuSource) {
        self.source = source
        state.answer = nil
        state.missed = 0
        state.pending = [:]
    }

    func refresh() async {
        guard isOpen, let source else { return }
        asked += 1
        let mine = asked
        let answer = try? await source.fetchEnvironments()
        guard self.source === source, mine > answered else { return }
        guard let answer else { state.missed += 1; return }
        answered = mine
        state.missed = 0
        state.dockerApp = answer.docker == "silent" ? DockerApp.installed() : nil
        state.answer = answer
    }

    /// Runs an action on a branch. There is no outcome when one already runs, or
    /// when another dashboard took over meanwhile.
    func run(_ action: InstanceAction, project: String) async -> ActionOutcome? {
        guard let source, state.pending[project] == nil else { return nil }
        state.pending[project] = action
        let outcome = await source.perform(action, project: project)
        guard self.source === source else { return nil }
        await refresh() // first, so that the row does not go back to its old state for a moment
        guard self.source === source else { return nil }
        state.pending[project] = nil
        return outcome
    }
}
