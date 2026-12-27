export class AppError extends Error {
  constructor(
    public readonly code: string,
    message: string,
    public readonly status = 400,
    public readonly details?: Record<string, unknown>,
    public readonly retryable = false
  ) {
    super(message);
    this.name = "AppError";
  }

  toJSON(requestId?: string): { error: Record<string, unknown> } {
    return {
      error: {
        code: this.code,
        message: this.message,
        retryable: this.retryable,
        ...(this.details ? { details: this.details } : {}),
        ...(requestId ? { request_id: requestId } : {}),
      },
    };
  }
}

export function isAppError(err: unknown): err is AppError {
  return err instanceof AppError;
}

export function validationError(message: string, details?: Record<string, unknown>): AppError {
  return new AppError("VALIDATION_ERROR", message, 422, details, false);
}

export function notFound(message = "Resource not found", details?: Record<string, unknown>): AppError {
  return new AppError("NOT_FOUND", message, 404, details, false);
}

export function forbidden(message = "Forbidden", details?: Record<string, unknown>): AppError {
  return new AppError("FORBIDDEN", message, 403, details, false);
}

export function conflict(code: string, message: string, details?: Record<string, unknown>): AppError {
  return new AppError(code, message, 409, details, false);
}

export function unprocessable(code: string, message: string, details?: Record<string, unknown>): AppError {
  return new AppError(code, message, 422, details, false);
}
