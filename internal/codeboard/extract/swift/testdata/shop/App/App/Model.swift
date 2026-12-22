import SwiftUI

@Observable
final class Model {
    var count = 0
    func tap() { count += 1; Haptics.buzz() }
}
