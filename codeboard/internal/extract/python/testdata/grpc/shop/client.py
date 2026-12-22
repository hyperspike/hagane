import grpc

from shop import pets_pb2_grpc


def fetch(name):
    with grpc.insecure_channel("localhost:50051") as channel:
        stub = pets_pb2_grpc.PetServiceStub(channel)
        return stub.GetPet(name)


class Watcher:
    def __init__(self, channel):
        self.stub = pets_pb2_grpc.PetServiceStub(channel)

    def watch(self):
        for pet in self.stub.ListPets(None):
            yield pet
