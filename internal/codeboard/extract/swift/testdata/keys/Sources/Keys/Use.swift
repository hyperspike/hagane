import Foundation

/// Through a parameter of protocol type.
func prove(with key: Signer) throws -> Data {
    try key.sign(Data())
}

/// Through a local initialised by calling a type.
func make() -> Data {
    let soft = SoftKey(seed: 1)
    return try! soft.sign(Data())
}

/// Through a local with a stated optional type.
func maybe() {
    let hard: HardKey? = nil
    _ = try? hard?.sign(Data())
}

/// key is bound twice, once with no stated type: unknown.
func both(key: Signer) {
    if let key = lookup() {
        key.sign()
    }
}

func lookup() -> Shadow? { nil }

/// A local whose type is not stated.
func fallback() {
    let s = lookup()!
    s.flicker()
}
