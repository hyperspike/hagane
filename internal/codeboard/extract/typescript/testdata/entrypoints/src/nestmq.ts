import { Processor, WorkerHost } from '@nestjs/bullmq';

@Processor({ name: 'video' })
export class VideoConsumer extends WorkerHost {
  async process(job: unknown) {}
  other() {}
}
