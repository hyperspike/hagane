const grpc = require('@grpc/grpc-js');
const { pets } = require('./loader');

function remote() {
  const stub = new pets.PetService('localhost:50051', grpc.credentials.createInsecure());
  stub.listPets({});
}

function notGrpc() {
  const m = new pets.Thing('x');
  m.getPet();
}

function staticClient() {
  const services = require('./pets_grpc_pb');
  const c = new services.PetServiceClient('localhost:50051', grpc.credentials.createInsecure());
  c.getPet({});
}
