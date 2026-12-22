import { Server } from "@grpc/grpc-js";
import { PetServiceService } from "./gen/pets";

export function start() {
  const server = new Server();
  server.addService(PetServiceService, {
    getPet(call, callback) {
      callback(null, call.request);
    },
    listPets: (call) => call.end(),
  });
}

export class LegacyPets implements IPetServiceServer {
  getPet(call: unknown, callback: unknown) {}
}
