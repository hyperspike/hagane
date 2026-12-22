import { createChannel, createClient } from "nice-grpc";
import { PetServiceClient } from "./gen/pets_grpc_pb";
import { PetServicePromiseClient } from "./gen/pets_grpc_web_pb";
import { PetServiceDefinition } from "./gen/pets_nice";

export function viaGrpcJs() {
  const client = new PetServiceClient("localhost:50051", null);
  client.getPet({}, () => {});
}

export async function viaWeb() {
  const web = new PetServicePromiseClient("https://api.example.com");
  return web.listPets({});
}

export async function viaNice() {
  const nice = createClient(PetServiceDefinition, createChannel("localhost:50051"));
  return nice.getPet({});
}
