import jax
import jax.numpy as jnp


def mean_squared_error(slope, intercept, x, y):
    predictions = slope * x + intercept
    return jnp.mean((predictions - y) ** 2)


x = jnp.linspace(-2.0, 2.0, 100)
y = 3.0 * x + 2.0

slope = 0.0
intercept = 0.0
learning_rate = 0.1
steps = 100

# Differentiate with respect to slope and intercept (arguments 0 and 1).
loss_gradients = jax.grad(mean_squared_error, argnums=(0, 1))
initial_loss = mean_squared_error(slope, intercept, x, y)
print(f"Initial loss: {initial_loss:.6f}")

for step in range(steps):
    slope_gradient, intercept_gradient = loss_gradients(slope, intercept, x, y)
    slope = slope - learning_rate * slope_gradient
    intercept = intercept - learning_rate * intercept_gradient

final_loss = mean_squared_error(slope, intercept, x, y)
print(f"Final loss after {steps} steps: {final_loss:.6f}")
print(f"Slope: {slope:.4f}, intercept: {intercept:.4f}")
