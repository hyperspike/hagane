// No framework imports: none of these is an entry point.
import { Observable } from 'rxjs';

declare const cron: any, queue: any, ch: any, nc: any, consumer: any, program: any, CronJob: any;

function work() {}

cron.schedule('* * * * *', work);
new CronJob('* * * * *', work);
queue.process(work);
ch.consume('tasks', work);
nc.subscribe('subject', { callback: work });
consumer.run({ eachMessage: work });
program.command('serve').action(work);
new Observable().subscribe(work);

import { Worker } from 'worker_threads';
import { Cron, MessagePattern, Process, Processor } from './decorators';

declare const schedule: any, Consumer: any, yargs: any;

schedule.scheduleJob('* * * * *', work);
new Worker('./thread.js', work);
Consumer.create({ queueUrl: 'q', handleMessage: work });
yargs().command('serve', 'start', {}, work);

@Processor('q')
class NotNest {
  @Cron('* * * * *')
  a() {}
  @MessagePattern('x')
  b() {}
  @Process()
  c() {}
}
