import Foundation
import Darwin
import UIKit
import SwiftUI
import NPVCore

private struct EnrollmentDevice: Decodable {
    let id: Int64
    let status: String

    var message: String {
        switch status {
        case "pending": "等待管理员批准。请与管理员核对下方公钥，批准后点「刷新状态」。如果已离开本页，可用原账号「登录并登记」查看结果。"
        case "rejected": "管理员已拒绝这台设备，请联系管理员。"
        case "active": "公钥已登记"
        case "provisioning": "正在登记公钥"
        case "apply_failed": "网关写入失败，请联系管理员在网页重试。"
        case "revoked", "revoking", "revoke_failed": "接入正在撤销或已撤销"
        default: "需要重新登记"
        }
    }
}

private struct EnrollmentSession: Decodable {
    let token: String
    let device: EnrollmentDevice?
}

private struct EnrollmentConfig: Decodable {
    let mode: String
    let name: String
    let host: String
    let port: Int
    let serverPublicKey: String
    let ipv4Address: String
    let ipv6Address: String
    let dns: [String]
}

private enum EnrollmentError: LocalizedError {
    case address, identity, response, simulated, configuration, rejected(String)

    var errorDescription: String? {
        switch self {
        case .address: "请填写完整的 HTTPS 地址，支持域名或公网 IPv4 地址。"
        case .identity: "设备密钥不可用。请返回配置页面检查设备身份。"
        case .response: "服务器响应无效。"
        case .simulated: "服务器返回的是模拟配置。"
        case .configuration: "无法保存 VPN 配置，请检查系统授权和连接状态。"
        case .rejected(let code):
            switch code {
            case "conflict": "邮箱或公钥已登记。已有账号时，请用「登录并登记」。"
            case "invalid_login": "邮箱或密码有误。"
            case "login_required": "请重新登录。"
            case "invalid_device": "请检查设备名称。"
            case "invalid_credentials_format": "请检查邮箱，密码需为 12–128 字节。"
            case "rate_limited": "操作过于频繁，请稍后重试。"
            case "capacity_reached": "服务器已达到设备或地址上限。"
            case "device_not_active": "设备尚未登记成功。"
            default: "服务器未能完成请求，请稍后重试。"
            }
        }
    }
}

private final class EnrollmentRedirectPolicy: NSObject, URLSessionTaskDelegate {
    func urlSession(_ session: URLSession, task: URLSessionTask, willPerformHTTPRedirection response: HTTPURLResponse,
                    newRequest request: URLRequest, completionHandler: @escaping @Sendable (URLRequest?) -> Void) {
        completionHandler(nil)
    }
}

private struct EnrollmentAPI {
    let base: URL

    init(address: String) throws {
        let input = address.trimmingCharacters(in: .whitespacesAndNewlines)
        guard let components = URLComponents(string: input), components.scheme?.lowercased() == "https",
              let host = components.host, host.contains("."), components.user == nil, components.password == nil,
              components.query == nil, components.fragment == nil, ["", "/"].contains(components.path),
              let base = components.url else { throw EnrollmentError.address }
        self.base = base
    }

    func send<T: Decodable>(_ path: [String], fields: [String: String]? = nil, token: String? = nil) async throws -> T {
        let url = (["api", "v1"] + path).reduce(base) { $0.appendingPathComponent($1) }
        var request = URLRequest(url: url, cachePolicy: .reloadIgnoringLocalCacheData, timeoutInterval: 12)
        request.setValue("application/json", forHTTPHeaderField: "Accept")
        if let fields {
            request.httpMethod = "POST"
            request.setValue("application/json", forHTTPHeaderField: "Content-Type")
            request.httpBody = try JSONEncoder().encode(fields)
        }
        if let token { request.setValue("Bearer " + token, forHTTPHeaderField: "Authorization") }
        let config = URLSessionConfiguration.ephemeral
        config.httpShouldSetCookies = false
        config.timeoutIntervalForResource = 20
        let session = URLSession(configuration: config)
        defer { session.invalidateAndCancel() }
        let (bytes, response) = try await session.bytes(for: request, delegate: EnrollmentRedirectPolicy())
        guard let http = response as? HTTPURLResponse else { throw EnrollmentError.response }
        var body = Data()
        for try await byte in bytes {
            guard body.count < 32_768 else { throw EnrollmentError.response }
            body.append(byte)
        }
        guard (200..<300).contains(http.statusCode) else {
            let fields = try? JSONDecoder().decode([String: String].self, from: body)
            throw EnrollmentError.rejected(fields?["error"] ?? "")
        }
        do { return try JSONDecoder().decode(T.self, from: body) }
        catch { throw EnrollmentError.response }
    }
}

@MainActor
struct EnrollmentView: View {
    @ObservedObject var controller: TunnelController
    @Environment(\.dismiss) private var dismiss
    @State private var address = ""
    @State private var email = ""
    @State private var password = ""
    @State private var name = "iPhone"
    @State private var session: EnrollmentSession?
    @State private var device: EnrollmentDevice?
    @State private var key = ""
    @State private var busy = false
    @State private var error: String?

    var body: some View {
        Form {
            if session == nil {
                Section("接入账号") {
                    TextField("https://域名或公网 IPv4 地址", text: $address)
                        .keyboardType(.URL).textInputAutocapitalization(.never).autocorrectionDisabled()
                    TextField("邮箱", text: $email)
                        .keyboardType(.emailAddress).textInputAutocapitalization(.never).autocorrectionDisabled()
                    SecureField("密码", text: $password)
                    TextField("设备名称", text: $name)
                }.disabled(busy)
                Section {
                    Button("注册并登记") { Task { await authenticate(register: true) } }
                    Button("登录并登记") { Task { await authenticate(register: false) } }
                }.disabled(busy || email.isEmpty || password.isEmpty || address.isEmpty)
                Text("每台新设备都需要管理员批准。提交时会发送设备名称、公钥、机型代号、iOS 和 App 版本。管理员可查看邮箱、最近登录和登记的时间及来源 IP、隧道地址和最近连接 IP。私钥留在本机。")
                    .font(.footnote).foregroundStyle(.secondary)
            }
            if let device {
                Section("登记结果") {
                    Text(device.message)
                    Button("刷新状态") { Task { await perform { try await refresh() } } }
                        .disabled(busy)
                    if device.status == "active" {
                        Button("保存 VPN 配置") { Task { await perform { try await save() } } }
                            .disabled(busy)
                    }
                }
            }
            if device != nil {
                Section("本机公钥 · 供管理员核对") {
                    Text(key).font(.footnote.monospaced()).textSelection(.enabled)
                }
            }
            if busy { ProgressView("正在处理…") }
            if let error { Text(error).foregroundStyle(.red) }
        }
        .navigationTitle("登记设备")
    }

    private func perform(_ action: () async throws -> Void) async {
        guard !busy else { return }
        busy = true
        error = nil
        defer { busy = false }
        do { try await action() }
        catch let failure as EnrollmentError {
            if case .rejected("login_required") = failure {
                session = nil; device = nil; key = ""
            }
            error = failure.errorDescription
        }
        catch { self.error = "操作失败，请检查服务器地址、网络连接或配置。" }
    }

    private func authenticate(register: Bool) async {
        await perform {
            let api = try EnrollmentAPI(address: address)
            defer { password = "" }
            if controller.publicKey.isEmpty { await controller.generateIdentity() }
            guard !controller.publicKey.isEmpty else { throw EnrollmentError.identity }
            key = controller.publicKey
            let credentials = ["email": email, "password": password]
            var system = utsname()
            let model = uname(&system) == 0 ? withUnsafeBytes(of: system.machine) {
                String(decoding: $0.prefix { $0 != 0 }, as: UTF8.self)
            } : ""
            let deviceFields = [
                "name": name, "publicKey": key, "model": model,
                "osVersion": UIDevice.current.systemVersion,
                "appVersion": Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String ?? ""
            ]
            if register {
                let result: EnrollmentSession = try await api.send(["register"], fields: credentials.merging(deviceFields) { _, new in new })
                guard let registered = result.device else { throw EnrollmentError.response }
                session = result
                device = registered
            } else {
                let result: EnrollmentSession = try await api.send(["login"], fields: credentials)
                device = try await api.send(["devices"], fields: deviceFields, token: result.token)
                session = result
            }
            // An already approved request may still be reaching the gateway.
            for _ in 0..<4 where device?.status == "provisioning" {
                try await Task.sleep(for: .milliseconds(600))
                try await refresh()
            }
        }
    }

    private func refresh() async throws {
        guard let session, let id = device?.id else { return }
        let api = try EnrollmentAPI(address: address)
        let devices: [EnrollmentDevice] = try await api.send(["devices"], token: session.token)
        guard let current = devices.first(where: { $0.id == id }) else { throw EnrollmentError.response }
        device = current
    }

    private func save() async throws {
        guard let session, let device, let identity = controller.identityID, key == controller.publicKey else { throw EnrollmentError.identity }
        let api = try EnrollmentAPI(address: address)
        let config: EnrollmentConfig = try await api.send(["devices", String(device.id), "configuration"], token: session.token)
        guard config.mode == "wireguard" else { throw EnrollmentError.simulated }
        guard config.host.caseInsensitiveCompare(api.base.host ?? "") == .orderedSame else { throw EnrollmentError.response }
        let profile = TunnelProfile(id: controller.profile?.id ?? UUID(), identityID: identity, name: config.name,
                                    endpoint: TunnelEndpoint(host: config.host, port: config.port),
                                    serverPublicKey: config.serverPublicKey, ipv4Address: config.ipv4Address, ipv6Address: config.ipv6Address,
                                    dnsServers: config.dns)
        try profile.validate()
        guard await controller.save(profile) else { throw EnrollmentError.configuration }
        dismiss()
    }
}
