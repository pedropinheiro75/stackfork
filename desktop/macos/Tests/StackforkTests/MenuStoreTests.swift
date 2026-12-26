import Foundation
import Testing
@testable import Stackfork

/// A dashboard that answers when the test says so.
@MainActor
final class SlowDashboard: MenuSource {
    private(set) var fetches: [CheckedContinuation<EnvironmentsResponse, any Error>] = []
    private(set) var actions: [CheckedContinuation<ActionOutcome, Never>] = []

    func fetchEnvironments() async throws -> EnvironmentsResponse { try await withCheckedThrowingContinuation { fetches.append($0) } }
    func perform(_ action: InstanceAction, project: String) async -> ActionOutcome { await withCheckedContinuation { actions.append($0) } }
}

/// Each test waits for answers that it gives itself. One that never comes is a
/// failure, not a test that never ends.
@MainActor
@Suite(.timeLimit(.minutes(1))) struct MenuStoreTests {
    let store: MenuStore
    init() {
        store = MenuStore { _ in }
        store.isOpen = true
    }

    private func answer(_ running: Int) throws -> EnvironmentsResponse {
        try Example.decode(#"{"running":\#(running),"total":9,"docker":"running","repos":[]}"#)
    }

    @Test func nothingIsAskedWhileTheMenuIsClosed() async {
        let dashboard = SlowDashboard()
        store.connect(dashboard)
        store.isOpen = false
        await store.refresh()
        #expect(dashboard.fetches.isEmpty)
        // an action is asked, and then nothing more
        let action = Task { await store.run(.down, project: "sf-x") }
        #expect(await eventually(timeout: 5) { dashboard.actions.count == 1 })
        dashboard.actions[0].resume(returning: .done(""))
        #expect(await action.value == .done(""))
        #expect(dashboard.fetches.isEmpty && store.state.pending.isEmpty)
    }

    @Test func anOlderAnswerDoesNotReplaceANewerOne() async throws {
        let dashboard = SlowDashboard()
        store.connect(dashboard)
        let first = Task { await store.refresh() }
        #expect(await eventually(timeout: 5) { dashboard.fetches.count == 1 })
        let second = Task { await store.refresh() }
        #expect(await eventually(timeout: 5) { dashboard.fetches.count == 2 })
        dashboard.fetches[1].resume(returning: try answer(2))
        await second.value
        dashboard.fetches[0].resume(returning: try answer(1))
        await first.value
        #expect(store.state.answer?.running == 2)
    }

    @Test func aMissCountsUntilTheNextAnswer() async throws {
        let dashboard = SlowDashboard()
        store.connect(dashboard)
        for n in 1...2 {
            let miss = Task { await store.refresh() }
            #expect(await eventually(timeout: 5) { dashboard.fetches.count == n })
            dashboard.fetches[n - 1].resume(throwing: URLError(.timedOut))
            await miss.value
            #expect(store.state.missed == n)
        }
        let hit = Task { await store.refresh() }
        #expect(await eventually(timeout: 5) { dashboard.fetches.count == 3 })
        dashboard.fetches[2].resume(returning: try answer(1))
        await hit.value
        #expect(store.state.missed == 0)
    }

    @Test func anActionShowsItsNewStateBeforeItEnds() async throws {
        let dashboard = SlowDashboard()
        store.connect(dashboard)
        let stop = Task { await store.run(.down, project: "sf-x") }
        #expect(await eventually(timeout: 5) { dashboard.actions.count == 1 })
        #expect(store.state.pending == ["sf-x": .down])
        #expect(await store.run(.up, project: "sf-x") == nil, "one at a time")
        dashboard.actions[0].resume(returning: .done("stopped"))
        #expect(await eventually(timeout: 5) { dashboard.fetches.count == 1 })
        #expect(store.state.pending == ["sf-x": .down], "the row waits for the new state")
        dashboard.fetches[0].resume(returning: try answer(0))
        #expect(await stop.value == .done("stopped"))
        #expect(store.state.pending.isEmpty)
    }

    /// The dashboard restarts while an action of the old one still ends.
    @Test func anotherDashboardKeepsItsOwnActions() async throws {
        let old = SlowDashboard(), new = SlowDashboard()
        store.connect(old)
        let first = Task { await store.run(.down, project: "sf-x") }
        #expect(await eventually(timeout: 5) { old.actions.count == 1 })
        old.actions[0].resume(returning: .failed("compose failed"))
        #expect(await eventually(timeout: 5) { old.fetches.count == 1 })
        store.connect(new)
        #expect(store.state.pending.isEmpty)
        let second = Task { await store.run(.up, project: "sf-x") }
        #expect(await eventually(timeout: 5) { new.actions.count == 1 })
        old.fetches[0].resume(returning: try answer(5))
        #expect(await first.value == nil)
        #expect(store.state.pending == ["sf-x": .up], "the action of the new dashboard still runs")
        #expect(store.state.answer == nil)
        new.actions[0].resume(returning: .done(""))
        #expect(await eventually(timeout: 5) { new.fetches.count == 1 })
        new.fetches[0].resume(returning: try answer(1))
        #expect(await second.value == .done(""))
    }
}
