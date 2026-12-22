import Foundation

/// Signs with some key.
public protocol Signer {
    func sign(_ data: Data) throws -> Data
}

public struct SoftKey: Signer {
    public init(seed: Int) {}
    public func sign(_ data: Data) throws -> Data { data }
}

public final class HardKey: Signer {
    public func sign(_ data: Data) throws -> Data { data }
}

/// Signs, but is no Signer.
public struct Odd {
    public func sign(_ data: Data) throws -> Data { data }
}

public struct Shadow {
    public func sign() {}
    public func flicker() {}
}
