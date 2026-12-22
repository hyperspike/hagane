// Framework imports, but calls that are not their entry points.
import Queue from 'bull';
import { connect } from 'nats';
import amqp from 'amqplib';
import { Kafka } from 'kafkajs';
import { program } from 'commander';
import cron from 'node-cron';

declare const cache: any, stream: any, task: any, ch: any, consumer: any;

function work() {}

cache.process(work);
stream.subscribe('x', work);
ch.consume(work);
consumer.run({ partitionsConsumedConcurrently: 2 });
cron.validate('* * * * *');
program.option('-v, --verbose').parse();
task.schedule('* * * * *', work);
