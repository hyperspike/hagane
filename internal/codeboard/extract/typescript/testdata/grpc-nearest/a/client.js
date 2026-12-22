const grpc = require('@grpc/grpc-js');
const protoLoader = require('@grpc/proto-loader');
const packageDefinition = protoLoader.loadSync(__dirname + '/protos/pets.proto');
const pets = grpc.loadPackageDefinition(packageDefinition).helloworld;

function main() {
  const client = new pets.PetService('localhost:50051', grpc.credentials.createInsecure());
  client.getPet({name: 'rex'}, () => {});
}
