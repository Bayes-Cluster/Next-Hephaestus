# Regression examples

Each script fits `y = 3x + 2` on the same 100 synthetic data points.

- [JAX](jax/regression.py) uses `jax.grad` and a Python loop to update the slope and intercept.
- [PyTorch](pytorch/regression.py) uses automatic differentiation and SGD.
- [scikit-learn](sklearn/regression.py) uses `LinearRegression.fit` to solve ordinary least squares.

Follow the [Quick Start](../README.md#quick-start) to submit a CPU Job and read
its logs. Each script reports a final loss close to zero and these parameters.

```text
Slope: 3.0000, intercept: 2.0000
```
