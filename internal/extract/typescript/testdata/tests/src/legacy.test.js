const { total } = require("./cart");

describe("legacy", function () {
  it("mocks", function () {
    jest.fn();
    total([]);
  });
});
