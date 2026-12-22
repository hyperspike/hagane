package com.pets.lambda

import com.amazonaws.services.lambda.runtime.Context
import com.amazonaws.services.lambda.runtime.RequestHandler
import com.amazonaws.services.lambda.runtime.events.*

class Handler : RequestHandler<S3Event, Unit> {
    override fun handleRequest(event: S3Event, ctx: Context) {}
}
