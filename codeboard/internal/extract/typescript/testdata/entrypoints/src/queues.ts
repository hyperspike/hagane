import Queue from 'bull';
import { Worker } from 'bullmq';
import { Kafka } from 'kafkajs';
import amqp from 'amqplib';
import { connect } from 'nats';
import { Consumer } from 'sqs-consumer';
import { sendEmail, onOrder } from './handlers';

const emails = new Queue('emails');
emails.process(sendEmail);
emails.process('welcome', 2, sendEmail);

class Mailer {
  private outbox = new Queue('outbox');
  start() {
    this.outbox.process(this.deliver.bind(this));
  }
  deliver(job: unknown) {}
}

new Worker('reports', async (job) => { onOrder(job); });

export async function kafka() {
  const k = new Kafka({ brokers: [] });
  const consumer = k.consumer({ groupId: 'orders-group' });
  await consumer.subscribe({ topic: 'orders' });
  await consumer.run({ eachMessage: onOrder });
  const audit = k.consumer({ groupId: 'audit' });
  await audit.run({ eachBatch: onOrder });
}

export async function rabbit() {
  const conn = await amqp.connect('amqp://localhost');
  const ch = await conn.createChannel();
  await ch.consume('tasks', onOrder, { noAck: false });
}

export async function nats() {
  const nc = await connect();
  nc.subscribe('updates.*', { callback: onOrder });
}

Consumer.create({ queueUrl: 'https://sqs/queue', handleMessage: onOrder });

class Injected {
  constructor(private readonly mailQueue: any) {}
  listen() {
    this.mailQueue.process('digest', (job: unknown) => sendEmail(job));
  }
}

new Worker('pdf', './processor.js');
