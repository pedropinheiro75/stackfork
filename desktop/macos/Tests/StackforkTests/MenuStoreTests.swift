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

@MainActor
@Suite struct MenuStoreTests {
    let store: MenuStore
    init() {
        store = MenuStore { _ in }
        store.isOpen = true
    }

    private final class Box<T> { var value: T? }

    /// The value of a task that must end by itself. Nothing can cancel the wait
    /// for an answer that never comes, so no test waits for the task: it would
    /// never end.
    private func ended<T: Sendable>(_ task: Task<T, Never>) async throws -> T {
        let box = Box<T>()
        Task { box.value = await task.value }
        try await until { box.value != nil }
        return try #require(box.value)
    }

    private func until(_ condition: @MainActor () -> Bool) async throws {
        let isTrue = await eventually(timeout: 5, condition)
        try #require(isTrue)
    }

    private func answer(_ running: Int) throws -> EnvironmentsResponse {
        try Example.decode(#"{"running":\#(running),"total":9,"docker":"running","repos":[]}"#)
    }

    @Test func nothingIsAskedWhileTheMenuIsClosed() async throws {
        let dashboard = SlowDashboard()
        store.connect(dashboard)
        store.isOpen = false
        try await ended(Task { await store.refresh() })
        #expect(dashboard.fetches.isEmpty)
        // an action is asked, and then nothing more
        let action = Task { await store.run(.down, project: "sf-x") }
        try await until { dashboard.actions.count == 1 }
        dashboard.actions[0].resume(returning: .done(""))
        #expect(try await ended(action) == .done(""))
        #expect(dashboard.fetches.isEmpty && store.state.pending.isEmpty)
    }

    @Test func anOlderAnswerDoesNotReplaceANewerOne() async throws {
        let dashboard = SlowDashboard()
        store.connect(dashboard)
        let first = Task { await store.refresh() }
        try await until { dashboard.fetches.count == 1 }
        let second = Task { await store.refresh() }
        try await until { dashboard.fetches.count == 2 }
        dashboard.fetches[1].resume(returning: try answer(2))
        try await ended(second)
        dashboard.fetches[0].resume(returning: try answer(1))
        try await ended(first)
        #expect(store.state.answer?.running == 2)
    }

    @Test func aMissCountsUntilTheNextAnswer() async throws {
        let dashboard = SlowDashboard()
        store.connect(dashboard)
        for n in 1...2 {
            let miss = Task { await store.refresh() }
            try await until { dashboard.fetches.count == n }
            dashboard.fetches[n - 1].resume(throwing: URLError(.timedOut))
            try await ended(miss)
            #expect(store.state.missed == n)
        }
        let hit = Task { await store.refresh() }
        try await until { dashboard.fetches.count == 3 }
        dashboard.fetches[2].resume(returning: try answer(1))
        try await ended(hit)
        #expect(store.state.missed == 0)
    }

    @Test func anActionShowsItsNewStateBeforeItEnds() async throws {
        let dashboard = SlowDashboard()
        store.connect(dashboard)
        let stop = Task { await store.run(.down, project: "sf-x") }
        try await until { dashboard.actions.count == 1 }
        #expect(store.state.pending == ["sf-x": .down])
        #expect(await store.run(.up, project: "sf-x") == nil, "one at a time")
        dashboard.actions[0].resume(returning: .done("stopped"))
        try await until { dashboard.fetches.count == 1 }
        #expect(store.state.pending == ["sf-x": .down], "the row waits for the new state")
        dashboard.fetches[0].resume(returning: try answer(0))
        #expect(try await ended(stop) == .done("stopped"))
        #expect(store.state.pending.isEmpty)
    }

    /// The dashboard restarts while an action of the old one still ends.
    @Test func anotherDashboardKeepsItsOwnActions() async throws {
        let old = SlowDashboard(), new = SlowDashboard()
        store.connect(old)
        let first = Task { await store.run(.down, project: "sf-x") }
        try await until { old.actions.count == 1 }
        old.actions[0].resume(returning: .failed("compose failed"))
        try await until { old.fetches.count == 1 }
        store.connect(new)
        #expect(store.state.pending.isEmpty)
        let second = Task { await store.run(.up, project: "sf-x") }
        try await until { new.actions.count == 1 }
        old.fetches[0].resume(returning: try answer(5))
        #expect(try await ended(first) == nil)
        #expect(store.state.pending == ["sf-x": .up], "the action of the new dashboard still runs")
        #expect(store.state.answer == nil)
        new.actions[0].resume(returning: .done(""))
        try await until { new.fetches.count == 1 }
        new.fetches[0].resume(returning: try answer(1))
        #expect(try await ended(second) == .done(""))
    }
}
