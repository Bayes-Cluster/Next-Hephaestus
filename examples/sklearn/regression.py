import numpy as np
from sklearn.linear_model import LinearRegression
from sklearn.metrics import mean_squared_error


x = np.linspace(-2.0, 2.0, 100)
y = 3.0 * x + 2.0

# scikit-learn expects one row per sample and one column per feature.
features = x.reshape(-1, 1)
model = LinearRegression()
model.fit(features, y)

predictions = model.predict(features)
loss = mean_squared_error(y, predictions)
print(f"Final loss: {loss:.6f}")
print(f"Slope: {model.coef_[0]:.4f}, intercept: {model.intercept_:.4f}")
