import Darwin
import Foundation
import Virtualization

let root = URL(fileURLWithPath: FileManager.default.currentDirectoryPath)
let linux = VZLinuxBootLoader(kernelURL: root.appendingPathComponent("Image"))
linux.initialRamdiskURL = root.appendingPathComponent("initrd")
linux.commandLine = "rdinit=/init console=hvc0 loglevel=5 panic=-1"
let machine = VZVirtualMachineConfiguration()
machine.bootLoader = linux
machine.cpuCount = 2
machine.memorySize = 512 << 20
machine.entropyDevices = [VZVirtioEntropyDeviceConfiguration()]
machine.socketDevices = [VZVirtioSocketDeviceConfiguration()]
let hasVolume = CommandLine.arguments.contains("volume")
let postgres = hasVolume && CommandLine.arguments.count == 4 && CommandLine.arguments[2] == "postgres-volume"
if hasVolume {
  let disk = try VZDiskImageStorageDeviceAttachment(
    url: root.appendingPathComponent("volume.img"), readOnly: false,
    cachingMode: .uncached, synchronizationMode: .full)
  let block = VZVirtioBlockDeviceConfiguration(attachment: disk)
  block.blockDeviceIdentifier = postgres ? "sf-pg17-volume" : "sf-test-volume"
  machine.storageDevices = [block]
}
let monitor = Pipe()
let port = VZVirtioConsoleDeviceSerialPortConfiguration()
port.attachment = VZFileHandleSerialPortAttachment(
  fileHandleForReading: nil, fileHandleForWriting: monitor.fileHandleForWriting)
machine.serialPorts = [port]
try machine.validate()
let vm = VZVirtualMachine(configuration: machine)
class Delegate: NSObject, VZVirtualMachineDelegate {
  // Console delivery and VM stop notifications may arrive in either order.
  var clean = false { didSet { finish() } }
  private var stopped = false
  private func finish() {
    if clean && stopped { exit(0) }
  }
  func guestDidStop(_ virtualMachine: VZVirtualMachine) {
    stopped = true
    finish()
  }
  func virtualMachine(_ virtualMachine: VZVirtualMachine, didStopWithError error: Error) {
    print(error)
    exit(2)
  }
}
let delegate = Delegate()
vm.delegate = delegate
var connection: VZVirtioSocketConnection?
func bridge(_ source: Int32, _ target: Int32) {
  DispatchQueue.global().async {
    var buf = [UInt8](repeating: 0, count: 4096)
    while true {
      let n = read(source, &buf, 4096)
      if n < 0 && errno == EINTR { continue }
      if n <= 0 {
        shutdown(target, SHUT_WR)
        return
      }
      buf.withUnsafeBytes { ptr in
        var offset = 0
        while offset < n {
          let count = write(target, ptr.baseAddress! + offset, n - offset)
          if count < 0 && errno == EINTR { continue }
          if count <= 0 { exit(3) }
          offset += count
        }
      }
    }
  }
}
// Only forward a complete, printable record from a failed storage trial.
func reportSession(_ console: String) {
  let prefix = "PG_SESSION "
  let records = console.split(whereSeparator: { $0.isNewline }).filter { $0.hasPrefix(prefix) }
  guard records.count == 1 else { return }
  var hex = records[0].dropFirst(prefix.count)
  guard !hex.isEmpty, hex.utf8.count <= 2560, hex.utf8.count % 2 == 0,
        hex.allSatisfy({ $0.isHexDigit }) else { return }
  var message = Data()
  while !hex.isEmpty {
    guard let byte = UInt8(hex.prefix(2), radix: 16), (32...126).contains(byte) else { return }
    message.append(byte)
    hex = hex.dropFirst(2)
  }
  message.append(10)
  FileHandle.standardError.write(message)
}

let expected = hasVolume
  ? "GUEST_VOLUME_" + (CommandLine.arguments.last ?? "")
  : (CommandLine.arguments.contains("disconnect") ? "GUEST_DISCONNECTED" : "GUEST_SHUTDOWN")
var console = ""
var connected = false
var stopping = false
monitor.fileHandleForReading.readabilityHandler = { handle in
  let text = String(decoding: handle.availableData, as: UTF8.self)
  DispatchQueue.main.async {
    if postgres {
      console += text
      if console.utf8.count > 32768 { exit(11) }
    } else {
      console = String((console + text).suffix(4096))
    }
    if console.contains("FAILED") || console.contains("Kernel panic") {
      if postgres { reportSession(console) }
      exit(4)
    }
    if CommandLine.arguments.contains("interrupt") || CommandLine.arguments.contains("checkout-interrupt") {
      if !stopping && console.contains("GUEST_INTERRUPT") {
        stopping = true
        vm.stop { error in exit(error == nil ? 0 : 9) }
      }
    } else if postgres {
      let lines = console.split(omittingEmptySubsequences: false, whereSeparator: { $0.isNewline }).dropLast()
      if lines.contains(where: { $0 == expected }) && !delegate.clean {
        let rows = lines.filter { $0.hasPrefix("PG_ROW ") }
        if expected == "GUEST_VOLUME_postgres-reopen" {
          guard rows.count == 1, let row = rows.first, row.utf8.count <= 80 else { exit(12) }
          FileHandle.standardOutput.write(Data((String(row) + "\n").utf8))
        } else if !rows.isEmpty { exit(12) }
        delegate.clean = true
      }
    } else if console.contains(expected) { delegate.clean = true }
    if !connected && console.contains("GUEST_LISTENING") {
      connected = true
      guard let socket = vm.socketDevices.first as? VZVirtioSocketDevice else { exit(5) }
      socket.connect(toPort: 7251) { result in
        switch result {
        case .success(let client):
          connection = client
          bridge(3, client.fileDescriptor)
          bridge(client.fileDescriptor, 3)
        case .failure(let error):
          print(error)
          exit(6)
        }
      }
    }
  }
}
DispatchQueue.main.asyncAfter(deadline: .now() + 15) { exit(7) }
vm.start { result in
  if case .failure(let error) = result {
    print(error)
    exit(8)
  }
}
dispatchMain()
