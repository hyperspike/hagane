module.exports = {
  setupFilesAfterEnv: ["<rootDir>/test/jest.setup.js"],
  snapshotSerializers: ["./test/serializer.js"],
};
