import { Navigate } from '@tanstack/react-router';

/** The circuit breaker is an agent rule now (issue 4788): its old address opens it there. */
export function CircuitBreakerMoved() {
  return <Navigate to={'/agent-policies' as never} hash="circuit_breaker" replace />;
}
