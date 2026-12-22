const grpc = require('@grpc/grpc-js');
const services = require('./pets_grpc_pb');

function main() {
  const server = new grpc.Server();
  server.addService(services.PetServiceService, {listPets: listPets});
}
