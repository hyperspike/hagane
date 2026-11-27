from shop import pets_pb2_grpc


class Pets(pets_pb2_grpc.PetServiceServicer):
    def GetPet(self, request, context):
        return request

    def helper(self):
        return None
